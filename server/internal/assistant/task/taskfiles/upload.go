package taskfiles

import (
	"context"

	"github.com/nwverse/persona/server/internal/proto"
)

// NodeCall calls a method of one computer's node.
type NodeCall func(ctx context.Context, method string, params, result any) error

// Upload saves data as name in the node's dest ("": its temp directory) in chunks and returns the path. An upload that
// fails on the way is given up at the node.
func Upload(ctx context.Context, call NodeCall, name string, data []byte, dest string) (string, error) {
	var begin struct {
		UploadID string `json:"upload_id"`
	}
	params := map[string]any{"name": name, "size": len(data)}
	if dest != "" {
		params["dest"] = dest
	}
	if err := call(ctx, "file.upload.begin", params, &begin); err != nil {
		return "", err
	}
	for off := 0; off < len(data); off += proto.UploadChunkBytes {
		end := min(off+proto.UploadChunkBytes, len(data))
		if err := call(ctx, "file.upload.chunk", map[string]any{"upload_id": begin.UploadID, "offset": off, "data": data[off:end]}, nil); err != nil {
			_ = call(context.WithoutCancel(ctx), "file.upload.abort", map[string]any{"upload_id": begin.UploadID}, nil)
			return "", err
		}
	}
	var out proto.UploadedFile
	if err := call(ctx, "file.upload.end", map[string]any{"upload_id": begin.UploadID}, &out); err != nil {
		return "", err
	}
	return out.Path, nil
}
