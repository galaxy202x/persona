package bot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const receiptCollection = "chat"
const receiptKeyPrefix = "send/"

const (
	segPending = "pending" // planned; a live run moves it before dispatch, a restart treats it as unknown
	segSending = "sending"
	segSent    = "sent"
	segUnknown = "unknown"
	segFailed  = "failed"
)

// segmentDoc is one platform message: the main text/card or one image/file. Each segment has its own
// stable Feishu uuid so a retry never makes the platform deduplicate a later segment against an earlier one.
type segmentDoc struct {
	Index     int    `json:"i"`
	Kind      string `json:"k"` // card | text | image | file
	UUID      string `json:"u"`
	State     string `json:"s"`
	MessageID string `json:"mid,omitempty"`
	UploadKey string `json:"uk,omitempty"`
}

// receiptDoc is the durable intent and per-segment outcome of one channel.send ref. The fingerprint binds
// the exact structured payload, so a reused ref with different content is a conflict, never a second send.
type receiptDoc struct {
	Ref         string       `json:"ref"`
	Fingerprint string       `json:"fp"`
	State       string       `json:"state"`
	MessageID   string       `json:"mid,omitempty"`
	Segments    []segmentDoc `json:"segs"`
	At          time.Time    `json:"at"`
	Err         string       `json:"err,omitempty"`
}

// recordsClient is the storage.records subset the receipt store needs (*ext.Hub).
type recordsClient interface {
	StorageRequest(ctx context.Context) (wire.StorageRequestResult, error)
	RecordsGet(ctx context.Context, p wire.RecordsGetParams) (wire.RecordsGetResult, error)
	RecordsCommit(ctx context.Context, batch ext.RecordBatch) (wire.RecordsCommitResult, error)
}

var (
	errFingerprintConflict = errors.New("send ref reused with different content or destination")
	errReceiptConflict     = errors.New("send receipt changed concurrently")
	// errDefiniteNotSent marks a failure before the message request reached the platform (token, upload,
	// cancellation, no owner): retrying the segment cannot duplicate a message.
	errDefiniteNotSent = errors.New("message definitely not sent")
)

func receiptKeyOf(ref string) string {
	sum := sha256.Sum256([]byte("send:" + ref))
	return receiptKeyPrefix + hex.EncodeToString(sum[:])
}

func messageIndexKey(messageID string) string {
	sum := sha256.Sum256([]byte("mid:" + messageID))
	return "mid/" + hex.EncodeToString(sum[:])
}

// fingerprintMarshal is the JSON encoder the fingerprint hashes. It is a test seam for the encode-error path.
var fingerprintMarshal = json.Marshal

// fingerprintOf hashes the structured params, so field boundaries cannot collide the way concatenation can.
// A payload that cannot be encoded is an error, never a fallback fingerprint that could merge two contents.
func fingerprintOf(p wire.ChannelSendParams) (string, error) {
	raw, err := fingerprintMarshal(p)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16]), nil
}

func (s *Service) loadReceipt(ctx context.Context, key string) (*receiptDoc, int64, bool, error) {
	if s.cfg.records == nil {
		return nil, 0, false, errors.New("records storage unavailable")
	}
	res, err := s.cfg.records.RecordsGet(ctx, wire.RecordsGetParams{Collection: receiptCollection, Keys: []string{key}})
	if err != nil {
		return nil, 0, false, err
	}
	for _, lookup := range res.Results {
		if lookup.Key != key || !lookup.Found || lookup.Record == nil {
			continue
		}
		data, err := ext.StorageValue(lookup.Record.DataB64)
		if err != nil {
			return nil, 0, false, err
		}
		var doc receiptDoc
		if err := json.Unmarshal(data, &doc); err != nil {
			return nil, 0, false, err
		}
		rev, _ := parseRevision(lookup.Record.Revision)
		return &doc, rev, true, nil
	}
	return nil, 0, false, nil
}

func parseRevision(v string) (int64, error) {
	var n int64
	for _, ch := range v {
		if ch < '0' || ch > '9' {
			return 0, errors.New("bad revision")
		}
		n = n*10 + int64(ch-'0')
	}
	return n, nil
}

// putReceipt commits one record at the expected revision. A commit error means the claim is not known to be
// stored; the caller must not dispatch a message.
func (s *Service) putReceipt(ctx context.Context, key string, expected int64, doc *receiptDoc) error {
	data, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	op, err := ext.RecordPut(receiptCollection, key, expected, []byte(key), data)
	if err != nil {
		return err
	}
	req, err := s.cfg.records.StorageRequest(ctx)
	if err != nil {
		return err
	}
	_, err = s.cfg.records.RecordsCommit(ctx, ext.RecordBatch{RequestID: req.RequestID, Ops: []wire.RecordOperation{op}})
	if err != nil {
		return errReceiptConflict
	}
	return nil
}

func (s *Service) indexMessage(ctx context.Context, messageID, key string) error {
	if messageID == "" {
		return nil
	}
	op, err := ext.RecordPut(receiptCollection, messageIndexKey(messageID), 0, []byte(messageIndexKey(messageID)), []byte(key))
	if err != nil {
		return err
	}
	req, err := s.cfg.records.StorageRequest(ctx)
	if err != nil {
		return err
	}
	_, err = s.cfg.records.RecordsCommit(ctx, ext.RecordBatch{RequestID: req.RequestID, Ops: []wire.RecordOperation{op}})
	return err
}

func (s *Service) receiptForMessage(ctx context.Context, messageID string) (string, error) {
	if s.cfg.records == nil || messageID == "" {
		return "", nil
	}
	res, err := s.cfg.records.RecordsGet(ctx, wire.RecordsGetParams{
		Collection: receiptCollection, Keys: []string{messageIndexKey(messageID)},
	})
	if err != nil {
		return "", err
	}
	for _, lookup := range res.Results {
		if lookup.Found && lookup.Record != nil {
			raw, err := ext.StorageValue(lookup.Record.DataB64)
			if err == nil {
				return string(raw), nil
			}
		}
	}
	return "", nil
}
