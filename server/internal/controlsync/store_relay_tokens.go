package controlsync

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// relay token 的明文只在签发响应里出现一次；库里只存 sha256。
// TTL 编在明文前缀里：库表按契约不设 expires_at，签名校验先读前缀判过期，
// 再用调用方送来的明文算 hash 对库，所以改前缀也过不了 hash 校验。
const relayTokenExpirySeparator = '.'

var (
	ErrRelayTokenNotFound = errors.New("controlsync: relay token not found")
	ErrRelayTokenInvalid  = errors.New("controlsync: relay token invalid")
	ErrRelayTokenRevoked  = errors.New("controlsync: relay token revoked")
	ErrRelayTokenExpired  = errors.New("controlsync: relay token expired")
)

// RelayToken 是给管理接口看的元数据，绝不包含明文或 hash。
type RelayToken struct {
	InstanceID string     `json:"instance_id"`
	Role       string     `json:"role"`
	Name       string     `json:"name"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
}

// RelayTokenIssued 是唯一一次返回明文的地方。
type RelayTokenIssued struct {
	Token string     `json:"token"`
	RelayToken
}

// IssueRelayToken 签发（或重新签发）某实例的 relay token。同一实例重签会替换旧 hash，
// 旧 token 立刻失效；role 与名字绑定在记录里，隧道握手时 role 必须一致。
func (s *Store) IssueRelayToken(ctx context.Context, instanceID, role, name string, ttl time.Duration) (RelayTokenIssued, error) {
	if s == nil || s.db == nil {
		return RelayTokenIssued{}, errors.New("controlsync: store closed")
	}
	instanceID = strings.TrimSpace(instanceID)
	if instanceID == "" {
		return RelayTokenIssued{}, fmt.Errorf("controlsync: relay token instance_id required")
	}
	if role != "worker" && role != "edge" {
		return RelayTokenIssued{}, fmt.Errorf("controlsync: relay token role must be worker or edge: %q", role)
	}
	name = strings.TrimSpace(name)
	if ttl <= 0 {
		return RelayTokenIssued{}, fmt.Errorf("controlsync: relay token ttl must be positive")
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return RelayTokenIssued{}, fmt.Errorf("controlsync: generate relay token: %w", err)
	}
	expires := s.now().Add(ttl).Unix()
	token := strconv.FormatInt(expires, 10) + relayTokenExpirySeparatorString + hex.EncodeToString(raw)
	now := s.now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.ExecContext(ctx, `
INSERT INTO relay_tokens(instance_id, token_hash, role, name, created_at, last_used_at, revoked_at)
VALUES (?, ?, ?, ?, ?, '', '')
ON CONFLICT(instance_id) DO UPDATE SET
	token_hash = excluded.token_hash, role = excluded.role, name = excluded.name,
	created_at = excluded.created_at, last_used_at = '', revoked_at = ''`,
		instanceID, hashRelayToken(token), role, name, now)
	if err != nil {
		return RelayTokenIssued{}, fmt.Errorf("controlsync: issue relay token: %w", err)
	}
	issued := s.now()
	return RelayTokenIssued{Token: token, RelayToken: RelayToken{
		InstanceID: instanceID, Role: role, Name: name, CreatedAt: issued,
	}}, nil
}

const relayTokenExpirySeparatorString = "."

func hashRelayToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// VerifyRelayToken 用调用方送来的明文查 hash、验 TTL 与吊销状态，返回记录里的角色。
// 查不到记录时返回 ErrRelayTokenNotFound —— 调用方据此回落到 legacy control-sync token。
func (s *Store) VerifyRelayToken(ctx context.Context, instanceID, token string, now time.Time) (RelayToken, error) {
	if s == nil || s.db == nil {
		return RelayToken{}, errors.New("controlsync: store closed")
	}
	rec, err := s.RelayTokenByInstance(ctx, instanceID)
	if err != nil {
		return RelayToken{}, err
	}
	if rec.RevokedAt != nil {
		return RelayToken{}, ErrRelayTokenRevoked
	}
	if hashRelayToken(token) != rec.tokenHash || rec.tokenHash == "" {
		return RelayToken{}, ErrRelayTokenInvalid
	}
	exp, err := relayTokenExpiry(token)
	if err != nil || !now.Before(time.Unix(exp, 0)) {
		return RelayToken{}, ErrRelayTokenExpired
	}
	if err := s.TouchRelayToken(ctx, instanceID, now); err != nil {
		return RelayToken{}, err
	}
	at := now.UTC()
	rec.LastUsedAt = &at
	return rec.RelayToken, nil
}

func relayTokenExpiry(token string) (int64, error) {
	i := strings.IndexByte(token, relayTokenExpirySeparator)
	if i <= 0 || i == len(token)-1 {
		return 0, ErrRelayTokenInvalid
	}
	return strconv.ParseInt(token[:i], 10, 64)
}

// RelayTokenByInstance 供管理与隧道鉴权使用；tokenHash 只在包内可见，不下发到 API 层。
type relayTokenRecord struct {
	RelayToken
	tokenHash string
}

func (s *Store) RelayTokenByInstance(ctx context.Context, instanceID string) (relayTokenRecord, error) {
	rec, err := s.scanRelayToken(s.db.QueryRowContext(ctx, `
SELECT instance_id, role, name, created_at, last_used_at, revoked_at, token_hash
FROM relay_tokens WHERE instance_id = ?`, instanceID))
	return rec, err
}

func (s *Store) scanRelayToken(row *sql.Row) (relayTokenRecord, error) {
	var (
		rec       relayTokenRecord
		created   string
		lastUsed  string
		revoked   string
		tokenHash string
	)
	err := row.Scan(&rec.InstanceID, &rec.Role, &rec.Name, &created, &lastUsed, &revoked, &tokenHash)
	if errors.Is(err, sql.ErrNoRows) {
		return relayTokenRecord{}, ErrRelayTokenNotFound
	}
	if err != nil {
		return relayTokenRecord{}, fmt.Errorf("controlsync: read relay token: %w", err)
	}
	rec.tokenHash = tokenHash
	rec.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return relayTokenRecord{}, fmt.Errorf("controlsync: relay token created_at: %w", err)
	}
	if lastUsed != "" {
		at, err := time.Parse(time.RFC3339Nano, lastUsed)
		if err != nil {
			return relayTokenRecord{}, fmt.Errorf("controlsync: relay token last_used_at: %w", err)
		}
		rec.LastUsedAt = &at
	}
	if revoked != "" {
		at, err := time.Parse(time.RFC3339Nano, revoked)
		if err != nil {
			return relayTokenRecord{}, fmt.Errorf("controlsync: relay token revoked_at: %w", err)
		}
		rec.RevokedAt = &at
	}
	return rec, nil
}

func (s *Store) TouchRelayToken(ctx context.Context, instanceID string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE relay_tokens SET last_used_at = ? WHERE instance_id = ?`,
		at.UTC().Format(time.RFC3339Nano), instanceID)
	return err
}

func (s *Store) ListRelayTokens(ctx context.Context) ([]RelayToken, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT instance_id, role, name, created_at, last_used_at, revoked_at, token_hash
FROM relay_tokens ORDER BY instance_id`)
	if err != nil {
		return nil, fmt.Errorf("controlsync: list relay tokens: %w", err)
	}
	defer rows.Close()
	out := []RelayToken{}
	for rows.Next() {
		var (
			rec       RelayToken
			created   string
			lastUsed  string
			revoked   string
			tokenHash string
		)
		if err := rows.Scan(&rec.InstanceID, &rec.Role, &rec.Name, &created, &lastUsed, &revoked, &tokenHash); err != nil {
			return nil, fmt.Errorf("controlsync: scan relay token: %w", err)
		}
		rec.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
		if err != nil {
			return nil, fmt.Errorf("controlsync: relay token created_at: %w", err)
		}
		if lastUsed != "" {
			at, err := time.Parse(time.RFC3339Nano, lastUsed)
			if err != nil {
				return nil, fmt.Errorf("controlsync: relay token last_used_at: %w", err)
			}
			rec.LastUsedAt = &at
		}
		if revoked != "" {
			at, err := time.Parse(time.RFC3339Nano, revoked)
			if err != nil {
				return nil, fmt.Errorf("controlsync: relay token revoked_at: %w", err)
			}
			rec.RevokedAt = &at
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Store) RevokeRelayToken(ctx context.Context, instanceID string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `
UPDATE relay_tokens SET revoked_at = ? WHERE instance_id = ? AND revoked_at = ''`,
		s.now().UTC().Format(time.RFC3339Nano), instanceID)
	if err != nil {
		return false, fmt.Errorf("controlsync: revoke relay token: %w", err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
