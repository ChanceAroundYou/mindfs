package update

import "strings"

// 更新源基址：一条管线，上游可不同。
//
// 原来三处 URL 把 GitHub 写死在正文里（release 下载、签名 manifest、release-notes），
// 于是「不每次发 GitHub release、从内网受控源更新」无从谈起。这里把它们收成两个基址，
// 留空即维持今天的 GitHub 行为；配成内网镜像后，镜像只要按同样的路径形状发布，
// 产物与**同一份签名 manifest**照旧校验——所以换源不等于降安全性。
//
// 注意镜像必须是 HTTP(S) 而不是 UNC 共享：更新任务/服务跑在 S4U 下，
// 令牌访问别的机器的共享通常缺网络凭据（经典的服务账户限制）。节点主动 GET
// 内网 HTTP 则没有这个问题。

const (
	defaultReleaseHost = "https://github.com/"
	defaultRawHost     = "https://raw.githubusercontent.com/"
)

// WithSources 覆盖两个基址。空串保持缺省（GitHub），因此调用方可以只配一个。
func (s *Service) WithSources(releaseBase, rawBase string) *Service {
	if s == nil {
		return s
	}
	s.releaseBase = strings.TrimSpace(releaseBase)
	s.rawBase = strings.TrimSpace(rawBase)
	return s
}

// releaseBaseURL 是产物与签名 manifest 的基址（不含尾部斜杠）。
func (s *Service) releaseBaseURL() string {
	if b := strings.TrimSpace(s.releaseBase); b != "" {
		return strings.TrimRight(b, "/")
	}
	return defaultReleaseHost + s.repo
}

// rawBaseURL 是 release-notes 的基址（不含尾部斜杠）。
func (s *Service) rawBaseURL() string {
	if b := strings.TrimSpace(s.rawBase); b != "" {
		return strings.TrimRight(b, "/")
	}
	return defaultRawHost + s.repo + "/main"
}

// releaseNotesURL 拼 release-notes 的完整地址。
func (s *Service) releaseNotesURL(path string) string {
	return s.rawBaseURL() + "/" + strings.TrimPrefix(strings.TrimSpace(path), "/")
}

// releaseDownloadURL 拼单个产物的下载地址。
func (s *Service) releaseDownloadURL(version, name string) string {
	return s.releaseBaseURL() + "/releases/download/" + version + "/" + name
}

// releaseManifestURL 拼签名 manifest 的地址。文件名与 GitHub 发布保持同形，
// 这样同一个镜像既能喂 GitHub 形状的客户端，也能喂本进程。
func (s *Service) releaseManifestURL(version string) string {
	return s.releaseDownloadURL(version, "mindfs_"+version+"_manifest.json")
}

// releaseTagURL 只用于展示（状态里的 ReleaseURL）。
func (s *Service) releaseTagURL(version string) string {
	return s.releaseBaseURL() + "/releases/tag/" + version
}
