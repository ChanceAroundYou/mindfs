package kanban

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"image"
	"image/draw"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const projectMediaLimit = 12 << 20
const projectDocLimit = 2 << 20

func readProjectMedia(base, rel string) ([]byte, error) {
	return readProjectMediaBounded(base, rel, projectMediaLimit)
}

func readProjectMediaBounded(base, rel string, limit int) ([]byte, error) {
	limit = min(limit, projectMediaLimit)
	unavailable := errors.New("RESOURCE_UNAVAILABLE")
	if !filepath.IsAbs(base) || len(rel) > 1024 {
		return nil, unavailable
	}
	real, err := filepath.EvalSymlinks(base)
	if err != nil || filepath.Clean(base) != real {
		return nil, unavailable
	}
	target := routerReadTarget{root: base}
	p, err := target.resolvePath(rel, routerReadResolveOptions{requireRegular: true})
	if err != nil {
		return nil, unavailable
	}
	if p.Info.Size() > int64(limit) {
		return nil, errors.New("RESOURCE_TOO_LARGE")
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, unavailable
	}
	defer root.Close()
	file, err := root.Open(filepath.FromSlash(p.Rel))
	if err != nil {
		return nil, unavailable
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !os.SameFile(info, p.Info) || !info.Mode().IsRegular() {
		return nil, unavailable
	}
	data, err := io.ReadAll(io.LimitReader(file, int64(limit)+1))
	if err != nil || len(data) > limit {
		return nil, unavailable
	}
	return data, nil
}

// Decode first, then re-encode only pixels. Never forward arbitrary bytes,
// metadata or a caller-supplied URL to the model provider.
func projectImage(data []byte) (string, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return "", errors.New("EXPECTED_PNG_JPEG_OR_GIF")
	}
	if cfg.Width < 1 || cfg.Height < 1 || cfg.Width > 16384 || cfg.Height > 16384 || cfg.Width > 16000000/cfg.Height {
		return "", errors.New("IMAGE_DIMENSIONS_EXCEEDED")
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return "", errors.New("INVALID_IMAGE")
	}
	// Transparent user screenshots should retain legible dark text on white.
	if opaque, ok := img.(interface{ Opaque() bool }); !ok || !opaque.Opaque() {
		dst := image.NewRGBA(img.Bounds())
		draw.Draw(dst, dst.Bounds(), image.White, image.Point{}, draw.Src)
		draw.Draw(dst, dst.Bounds(), img, img.Bounds().Min, draw.Over)
		img = dst
	}
	var buf bytes.Buffer
	if err = jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil || buf.Len() > 3<<20 {
		return "", errors.New("IMAGE_TOO_LARGE")
	}
	return "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}

func projectDocument(ctx context.Context, data []byte, rel string, offset int) (string, error) {
	var err error
	switch strings.ToLower(filepath.Ext(rel)) {
	case ".pdf":
		data, err = projectPDFText(ctx, data)
	case ".docx":
		data, err = projectWordText(data)
	case ".jpeg", ".jpg", ".png", ".gif":
		return "", errors.New("IMAGE_REQUIRES_ROUTER_VIEW_IMAGE")
	}
	if err != nil {
		return "", err
	}
	if len(data) > projectDocLimit {
		return "", errors.New("DOCUMENT_TOO_LARGE")
	}
	text, err := decodeRouterReadText(data, false, false)
	if err != nil {
		return "", err
	}
	clean, redacted := redactRouterReadContent(text)
	runes := []rune(clean)
	if offset > len(runes) {
		return "", errors.New("INVALID_OFFSET")
	}
	end := min(len(runes), offset+4000)
	out := map[string]any{"name": filepath.Base(rel), "text": string(runes[offset:end]), "offset": offset, "redacted": redacted, "truncated": end < len(runes)}
	if end < len(runes) {
		out["next_offset"] = end
	}
	b, err := json.Marshal(out)
	return string(b), err
}

func projectWordText(data []byte) ([]byte, error) {
	invalid := errors.New("DOCX_UNREADABLE")
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, invalid
	}
	for _, file := range zr.File {
		if file.Name != "word/document.xml" {
			continue
		}
		if file.UncompressedSize64 > projectMediaLimit {
			return nil, invalid
		}
		rd, err := file.Open()
		if err != nil {
			return nil, invalid
		}
		defer rd.Close()
		d := xml.NewDecoder(io.LimitReader(rd, projectMediaLimit+1))
		var out bytes.Buffer
		for {
			tok, err := d.Token()
			if err == io.EOF {
				return out.Bytes(), nil
			}
			if err != nil {
				return nil, invalid
			}
			switch tag := tok.(type) {
			case xml.StartElement:
				if tag.Name.Local == "t" {
					var text string
					if d.DecodeElement(&text, &tag) != nil {
						return nil, invalid
					}
					out.WriteString(text)
				}
			case xml.EndElement:
				if tag.Name.Local == "p" {
					out.WriteByte('\n')
				}
			}
			if out.Len() > projectDocLimit {
				return nil, invalid
			}
		}
	}
	return nil, invalid
}

func projectPDFText(ctx context.Context, data []byte) ([]byte, error) {
	cmdPath, err := exec.LookPath("pdftotext")
	if err != nil || !filepath.IsAbs(cmdPath) {
		return nil, errors.New("PDF_READER_UNAVAILABLE")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, cmdPath, "-enc", "UTF-8", "-", "-")
	cmd.Stdin = bytes.NewReader(data)
	cmd.Env = []string{"LANG=C"}
	stdout, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return nil, errors.New("PDF_READER_UNAVAILABLE")
	}
	result, err := io.ReadAll(io.LimitReader(stdout, projectDocLimit+1))
	if err != nil || len(result) > projectDocLimit {
		cancel()
	}
	if cmd.Wait() != nil || err != nil || len(result) > projectDocLimit {
		return nil, errors.New("PDF_UNREADABLE_OR_TOO_LARGE")
	}
	if len(bytes.TrimSpace(result)) == 0 {
		return nil, errors.New("PDF_NO_TEXT_LAYER")
	}
	return result, nil
}
