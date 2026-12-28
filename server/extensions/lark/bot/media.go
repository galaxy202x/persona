package bot

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"path"
	"strings"

	"github.com/nwverse/persona/server/extensions/lark/botcodec"
)

const (
	maxImageBytes = 3 << 20
	maxFileBytes  = 50 << 20
)

// uploadImage uploads a JPEG/PNG and returns the platform image key.
func (a *feishuAPI) uploadImage(ctx context.Context, name, mime, dataB64 string) (string, error) {
	data, err := decodeBlob(dataB64)
	if err != nil {
		return "", err
	}
	if len(data) > maxImageBytes {
		return "", &platformError{status: http.StatusBadRequest, msg: "image too large"}
	}
	body, contentType, err := botcodec.ImageUpload(name, imageExtension(name, mime), data)
	if err != nil {
		return "", err
	}
	data2, err := a.postMultipart(ctx, "/open-apis/im/v1/images", body, contentType)
	if err != nil {
		return "", err
	}
	return keyFromUpload(data2, "image_key")
}

// uploadFile uploads a file and returns the platform file key.
func (a *feishuAPI) uploadFile(ctx context.Context, name, mime, dataB64 string) (string, error) {
	data, err := decodeBlob(dataB64)
	if err != nil {
		return "", err
	}
	if len(data) > maxFileBytes {
		return "", &platformError{status: http.StatusBadRequest, msg: "file too large"}
	}
	body, contentType, err := fileUpload(name, data)
	if err != nil {
		return "", err
	}
	data2, err := a.postMultipart(ctx, "/open-apis/im/v1/files", body, contentType)
	if err != nil {
		return "", err
	}
	return keyFromUpload(data2, "file_key")
}

func decodeBlob(b64 string) ([]byte, error) {
	return base64.StdEncoding.DecodeString(b64)
}

// uploadBlob uploads one media segment. Uploads create no message, so any failure is definitely
// not-sent and retryable under the same segment.
func (a *feishuAPI) uploadBlob(ctx context.Context, pl plannedSegment) (string, error) {
	if pl.blob == nil {
		return "", fmt.Errorf("%w: missing media blob", errDefiniteNotSent)
	}
	var (
		key string
		err error
	)
	if pl.kind == "image" {
		key, err = a.uploadImage(ctx, pl.blob.Name, pl.blob.Mime, pl.blob.Data)
	} else {
		key, err = a.uploadFile(ctx, pl.blob.Name, pl.blob.Mime, pl.blob.Data)
	}
	if err != nil {
		return "", fmt.Errorf("%w: upload %s: %v", errDefiniteNotSent, pl.kind, err)
	}
	return key, nil
}

func imageExtension(name, mime string) string {
	switch strings.ToLower(mime) {
	case "image/png":
		return ".png"
	case "image/jpeg", "image/jpg":
		return ".jpg"
	}
	if ext := strings.ToLower(path.Ext(name)); ext == ".png" || ext == ".jpg" || ext == ".jpeg" {
		return ext
	}
	return ".jpg"
}

// fileUpload builds the multipart body with the file metadata fields first.
func fileUpload(name string, data []byte) ([]byte, string, error) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for key, value := range map[string]string{
		"file_type": "stream",
		"file_name": path.Base(name),
	} {
		if err := w.WriteField(key, value); err != nil {
			return nil, "", err
		}
	}
	part, err := w.CreateFormFile("file", path.Base(name))
	if err != nil {
		return nil, "", err
	}
	if _, err := part.Write(data); err != nil {
		return nil, "", err
	}
	if err := w.Close(); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), w.FormDataContentType(), nil
}

func (a *feishuAPI) postMultipart(ctx context.Context, p string, body []byte, contentType string) (json.RawMessage, error) {
	token, err := a.token(ctx)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(a.domain, "/")+p, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", contentType)
	resp, err := a.http.Do(req)
	if err != nil {
		return nil, &platformError{transport: true, msg: err.Error()}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, &platformError{transport: true, msg: err.Error()}
	}
	var env struct {
		Code int             `json:"code"`
		Msg  string          `json:"msg"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, &platformError{status: resp.StatusCode, transport: true, msg: "invalid upload response"}
	}
	if resp.StatusCode/100 != 2 || env.Code != 0 {
		return nil, &platformError{status: resp.StatusCode, code: env.Code, msg: env.Msg}
	}
	return env.Data, nil
}

func keyFromUpload(data json.RawMessage, field string) (string, error) {
	var out map[string]string
	if err := json.Unmarshal(data, &out); err != nil {
		return "", &platformError{transport: true, msg: "invalid upload data"}
	}
	key := out[field]
	if key == "" {
		return "", &platformError{status: 200, transport: true, msg: "missing upload key"}
	}
	return key, nil
}
