package orca

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/proto"
)

// imageKeep is how long an image written for Orca stays: it only has to last until Orca has read it.
const imageKeep = 24 * time.Hour

// Images writes the phone's images out as files for Orca (Orca takes images as files on this machine), named by
// their content, in a folder of this user only; images older than imageKeep go first.
func Images(images []proto.Image) ([]string, error) {
	if len(images) == 0 {
		return nil, nil
	}
	dir, err := localpath.PrivateCacheDir("orca-images")
	if err != nil {
		return nil, fmt.Errorf("image: %w", err)
	}
	pruneOlder(dir, imageKeep)
	var paths []string
	for _, img := range images {
		data := stripDataURLBase64(img.Data)
		raw, err := base64.StdEncoding.DecodeString(data)
		if err != nil {
			return nil, fmt.Errorf("image: %w", err)
		}
		ext := imageExtForMime(img.Mime)
		sum := sha256.Sum256(raw)
		p := filepath.Join(dir, hex.EncodeToString(sum[:12])+ext)
		if err := os.WriteFile(p, raw, 0o600); err != nil {
			return nil, err
		}
		paths = append(paths, p)
	}
	return paths, nil
}

// stripDataURLBase64 strips a short case-insensitive ";base64," data-URL header
// without scanning or allocating a copy of the base64 payload.
func stripDataURLBase64(data string) string {
	const marker = ";base64,"
	limit := min(len(data), 256)
	comma := strings.IndexByte(data[:limit], ',')
	if comma < len(marker)-1 {
		return data
	}
	start := comma - (len(marker) - 1)
	if strings.EqualFold(data[start:comma+1], marker) {
		return data[comma+1:]
	}
	return data
}

func imageExtForMime(rawMime string) string {
	mediaType, _, err := mime.ParseMediaType(rawMime)
	if err != nil {
		mediaType = strings.ToLower(strings.TrimSpace(rawMime))
	}
	switch mediaType {
	case "image/jpeg":
		return ".jpg"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	case "image/heic":
		return ".heic"
	case "image/heif":
		return ".heif"
	default:
		return ".png"
	}
}

// pictureMax bounds a picture Pictures reads back.
const pictureMax = 32 << 20

// Pictures reads the pictures of a waiting message back from their files on this computer, for an app's message box; one
// that is gone, too large or no picture is left out.
func Pictures(paths []string) []proto.Image {
	var out []proto.Image
	for _, path := range paths {
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() || info.Size() > pictureMax {
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		mimeType := http.DetectContentType(raw)
		switch strings.ToLower(filepath.Ext(path)) {
		case ".heic":
			mimeType = "image/heic" // which the content does not tell here
		case ".heif":
			mimeType = "image/heif"
		}
		if strings.HasPrefix(mimeType, "image/") {
			out = append(out, proto.Image{Mime: mimeType, Data: base64.StdEncoding.EncodeToString(raw)})
		}
	}
	return out
}

// pruneOlder removes entries in dir whose modification time is older than keep.
func pruneOlder(dir string, keep time.Duration) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > keep {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}
