package quota

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	// NativeService is the ConnectRPC service prefix served by agy's local language server.
	NativeService = "/exa.language_server_pb.LanguageServerService/"
	// StatusTimeout bounds a single local GetUserStatus HTTP probe.
	StatusTimeout = 1500 * time.Millisecond
	// serverTokenEnv is the environment variable agy's language server reads its CSRF token from.
	serverTokenEnv = "ANTIGRAVITY_SERVER_CSRF_TOKEN"
)

// NewCSRFToken returns a fresh 256-bit hex token for a private `agy acp` child's local language server.
func NewCSRFToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// WithServerTokenEnv returns a copy of env with ANTIGRAVITY_SERVER_CSRF_TOKEN set to token,
// replacing any inherited or empty entry so the spawned `agy acp` process and its caller agree.
func WithServerTokenEnv(env []string, token string) []string {
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if k, _, ok := strings.Cut(kv, "="); ok && (k == serverTokenEnv || (runtime.GOOS == "windows" && strings.EqualFold(k, serverTokenEnv))) {
			continue
		}
		out = append(out, kv)
	}
	return append(out, serverTokenEnv+"="+token)
}

// WaitHTTPPort polls path for up to one second until agy's native log reports its local HTTP port.
func WaitHTTPPort(ctx context.Context, path string) int {
	if path == "" {
		return 0
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for ctx.Err() == nil {
		if f, err := os.Open(path); err == nil {
			raw, err := io.ReadAll(io.LimitReader(f, 1<<20))
			_ = f.Close()
			if err == nil {
				if port := httpPort(raw); port != 0 {
					return port
				}
			}
		}
		select {
		case <-ctx.Done():
			return 0
		case <-tick.C:
		}
	}
	return 0
}

type acpParams struct {
	ProtocolVersion    int               `json:"protocolVersion,omitempty"`
	ClientCapabilities *struct{}         `json:"clientCapabilities,omitempty"`
	ClientInfo         map[string]string `json:"clientInfo,omitempty"`
}

// ProbeACP starts the native service only after negotiating ACP version 1.
func ProbeACP(out *json.Encoder, lines *bufio.Scanner) bool {
	if out == nil || lines == nil {
		return false
	}
	init := acpParams{
		ProtocolVersion: 1, ClientCapabilities: &struct{}{},
		ClientInfo: map[string]string{"name": "persona", "version": "0.1.0"},
	}
	return acpCall(out, lines, 1, "initialize", init) && acpCall(out, lines, 2, "session/list", acpParams{})
}

func isNonNullJSON(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}

// Skip shell startup output and unrelated notifications until the matching reply.
func acpCall(out *json.Encoder, lines *bufio.Scanner, id int, method string, params acpParams) bool {
	request := struct {
		JSONRPC string    `json:"jsonrpc"`
		ID      int       `json:"id"`
		Method  string    `json:"method"`
		Params  acpParams `json:"params"`
	}{"2.0", id, method, params}
	if err := out.Encode(request); err != nil {
		return false
	}
	for lines.Scan() {
		var reply struct {
			ID     *int            `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if json.Unmarshal(lines.Bytes(), &reply) == nil && reply.ID != nil && *reply.ID == id && (len(reply.Result) > 0 || len(reply.Error) > 0) {
			if !isNonNullJSON(reply.Result) || isNonNullJSON(reply.Error) {
				return false
			}
			if method == "initialize" {
				var init struct {
					ProtocolVersion int `json:"protocolVersion"`
				}
				return json.Unmarshal(reply.Result, &init) == nil && init.ProtocolVersion == 1
			}
			return true
		}
	}
	return false
}

// NativeHTTPClient returns a loopback HTTP client with keep-alives and redirects disabled.
func NativeHTTPClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// ReadNativeJSON posts a ConnectRPC JSON request to agy's local HTTP language server.
// When csrfToken is non-empty, it is sent in the X-Codeium-Csrf-Token header (required by agy 1.6.0+).
func ReadNativeJSON(ctx context.Context, client *http.Client, port int, csrfToken, method, body string, limit int64) ([]byte, error) {
	if ctx == nil {
		return nil, errors.New("Antigravity native request requires context")
	}
	if client == nil {
		return nil, errors.New("Antigravity native request requires HTTP client")
	}
	if port <= 0 || port > 65535 {
		return nil, errors.New("Antigravity native request port out of range")
	}
	if limit < 0 {
		return nil, errors.New("Antigravity native response size limit must be non-negative")
	}
	url := "http://127.0.0.1:" + strconv.Itoa(port) + NativeService + method
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	if csrfToken != "" {
		req.Header.Set("X-Codeium-Csrf-Token", csrfToken)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("Antigravity native request failed")
	}
	readLimit := limit
	if readLimit < math.MaxInt64 {
		readLimit++
	}
	payload, err := io.ReadAll(io.LimitReader(resp.Body, readLimit))
	if err != nil {
		return nil, err
	}
	if int64(len(payload)) > limit {
		return nil, errors.New("Antigravity native response exceeds size limit")
	}
	return payload, nil
}

// QueryUserStatusPort calls GetUserStatus on the local language server and parses its identity facts.
func QueryUserStatusPort(ctx context.Context, client *http.Client, port int, csrfToken string) (userStatus, bool) {
	if ctx == nil || client == nil || port <= 0 || port > 65535 {
		return userStatus{}, false
	}
	ctx, cancel := context.WithTimeout(ctx, StatusTimeout)
	defer cancel()
	payload, err := ReadNativeJSON(ctx, client, port, csrfToken, "GetUserStatus", `{"metadata":{}}`, 64<<10)
	if err != nil {
		return userStatus{}, false
	}
	return ParseUserStatusJSON(payload)
}
