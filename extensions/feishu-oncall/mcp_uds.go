package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

type mcpToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

func localReadTool(id string) bool {
	return id == "feishuoncall_health" || id == "feishuoncall_policy_get"
}

func mcpToolSpecsFromManifest() []mcpToolSpec {
	var m wire.Manifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		return nil
	}
	specs := make([]mcpToolSpec, 0, len(m.Contributes.McpTools))
	for _, t := range m.Contributes.McpTools {
		if !localReadTool(string(t.ID)) || t.Access != "read" {
			continue
		}
		schema := json.RawMessage(t.InputSchema)
		if len(schema) == 0 {
			schema = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		specs = append(specs, mcpToolSpec{
			Name:        string(t.ID),
			Description: t.Description,
			InputSchema: schema,
		})
	}
	return specs
}

func manifestVersionString() string {
	var m struct {
		Version string `json:"version"`
	}
	_ = json.Unmarshal(manifest, &m)
	return m.Version
}

// --- Private Unix Domain Socket RPC Server (0600, zero TCP ports) ---

type udsRPCRequest struct {
	Method    string          `json:"method"`
	Name      string          `json:"name,omitempty"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

type udsRPCResponse struct {
	OK    bool          `json:"ok"`
	Text  string        `json:"text,omitempty"`
	Tools []mcpToolSpec `json:"tools,omitempty"`
	Error string        `json:"error,omitempty"`
}

type udsMCPServer struct {
	sockPath string
	app      *extensionApp

	mu          sync.Mutex
	ln          net.Listener
	createdStat os.FileInfo
	closed      bool
	occupied    bool
}

func newUDSMCPServer(sockPath string, app *extensionApp) *udsMCPServer {
	return &udsMCPServer{
		sockPath: strings.TrimSpace(sockPath),
		app:      app,
	}
}

func (s *udsMCPServer) status() string {
	if s == nil {
		return "not_started"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed && s.occupied {
		return "occupied"
	}
	if s.ln != nil && s.createdStat != nil {
		if st, err := os.Lstat(s.sockPath); err == nil && os.SameFile(st, s.createdStat) {
			return "ready"
		}
	}
	return "not_started"
}

func isSocketActivelyListening(sockPath string) bool {
	conn, err := net.DialTimeout("unix", sockPath, 250*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func (s *udsMCPServer) Start(ctx context.Context) error {
	if s.sockPath == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.sockPath), 0o700); err != nil {
		return fmt.Errorf("mkdir for uds socket: %w", err)
	}

	// Never clobber an actively-listening live socket (e.g. when `personad extension test` runs
	// alongside the live extension process). Wait briefly for an old process exiting during upgrade.
	if info, err := os.Lstat(s.sockPath); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return fmt.Errorf("refusing to replace a non-socket")
		}
		stillAlive := false
		ticker := time.NewTicker(150 * time.Millisecond)
		defer ticker.Stop()
		for i := 0; i < 4; i++ {
			if !isSocketActivelyListening(s.sockPath) {
				stillAlive = false
				break
			}
			stillAlive = true
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ticker.C:
			}
		}
		if stillAlive {
			s.mu.Lock()
			s.occupied = true
			s.mu.Unlock()
			return nil
		}
		_ = os.Remove(s.sockPath)
	}

	ln, err := net.Listen("unix", s.sockPath)
	if err != nil {
		return fmt.Errorf("listen unix %s: %w", s.sockPath, err)
	}
	if err := os.Chmod(s.sockPath, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(s.sockPath)
		return fmt.Errorf("chmod 0600 %s: %w", s.sockPath, err)
	}
	st, _ := os.Stat(s.sockPath)

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = ln.Close()
		_ = os.Remove(s.sockPath)
		return nil
	}
	s.occupied = false
	s.ln = ln
	s.createdStat = st
	s.mu.Unlock()

	go func() {
		<-ctx.Done()
		s.Stop()
	}()
	go s.acceptLoop(ctx, ln)
	return nil
}

func (s *udsMCPServer) Stop() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	ln := s.ln
	st := s.createdStat
	sockPath := s.sockPath
	s.ln = nil
	s.createdStat = nil
	s.mu.Unlock()

	if ln != nil {
		_ = ln.Close()
		if st != nil && sockPath != "" {
			if cur, err := os.Stat(sockPath); err == nil && os.SameFile(st, cur) {
				_ = os.Remove(sockPath)
			}
		}
	}
}

func (s *udsMCPServer) acceptLoop(ctx context.Context, ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		go s.handleConn(ctx, conn)
	}
}

func (s *udsMCPServer) handleConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(60 * time.Second))

	var req udsRPCRequest
	if err := json.NewDecoder(io.LimitReader(conn, 4<<20)).Decode(&req); err != nil {
		_ = json.NewEncoder(conn).Encode(udsRPCResponse{OK: false, Error: "invalid request: " + err.Error()})
		return
	}

	switch req.Method {
	case "tools/list":
		_ = json.NewEncoder(conn).Encode(udsRPCResponse{
			OK:    true,
			Tools: mcpToolSpecsFromManifest(),
		})
	case "tools/call":
		callCtx, cancel := context.WithTimeout(ctx, 55*time.Second)
		defer cancel()
		text, err := s.app.executeTool(callCtx, req.Name, req.Arguments)
		if err != nil {
			_ = json.NewEncoder(conn).Encode(udsRPCResponse{OK: false, Error: err.Error()})
			return
		}
		_ = json.NewEncoder(conn).Encode(udsRPCResponse{OK: true, Text: text})
	default:
		_ = json.NewEncoder(conn).Encode(udsRPCResponse{OK: false, Error: "unknown method: " + req.Method})
	}
}

func callUDSRPC(sockPath string, req udsRPCRequest) (*udsRPCResponse, error) {
	conn, err := net.DialTimeout("unix", sockPath, 5*time.Second)
	if err != nil {
		return nil, fmt.Errorf("local read-only socket unavailable; check extension status")
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(60 * time.Second))

	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return nil, fmt.Errorf("local request failed")
	}
	var resp udsRPCResponse
	if err := json.NewDecoder(io.LimitReader(conn, 8<<20)).Decode(&resp); err != nil {
		return nil, fmt.Errorf("invalid local response")
	}
	return &resp, nil
}

// --- JSON-RPC 2.0 MCP Stdio Server (`feishu-oncall --mcp-stdio`) ---

type jsonRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

const maxMCPStdioLineBytes = 4 << 20

func sendMCPParseError(send func(map[string]any)) {
	send(map[string]any{
		"jsonrpc": "2.0",
		"id":      nil,
		"error":   map[string]any{"code": -32700, "message": "Parse error"},
	})
}

// Read one newline-delimited request without retaining more than max bytes.
// An oversized line is drained to its delimiter so later requests resynchronize.
func readMCPStdioLine(r *bufio.Reader, max int) (line []byte, tooLarge bool, err error) {
	var buf []byte
	for {
		frag, readErr := r.ReadSlice('\n')
		if !tooLarge {
			if len(buf)+len(frag) > max {
				tooLarge = true
				buf = nil
			} else {
				buf = append(buf, frag...)
			}
		}
		if readErr == nil {
			return buf, tooLarge, nil
		}
		if errors.Is(readErr, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(readErr, io.EOF) {
			return buf, tooLarge, io.EOF
		}
		return buf, tooLarge, readErr
	}
}

func runMCPStdio(sockPath string, in io.Reader, out io.Writer) error {
	if strings.TrimSpace(sockPath) == "" {
		sockPath = defaultSocketPath()
	}
	reader := bufio.NewReaderSize(in, 64*1024)
	var writeMu sync.Mutex
	send := func(payload map[string]any) {
		raw, err := json.Marshal(payload)
		if err != nil {
			return
		}
		raw = append(raw, '\n')
		writeMu.Lock()
		_, _ = out.Write(raw)
		writeMu.Unlock()
	}

	for {
		line, tooLarge, err := readMCPStdioLine(reader, maxMCPStdioLineBytes)
		if tooLarge {
			sendMCPParseError(send)
		} else if len(line) > 0 {
			trimmed := strings.TrimSpace(string(line))
			if trimmed != "" {
				handleMCPStdioLine(sockPath, trimmed, send)
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

func handleMCPStdioLine(sockPath, trimmed string, send func(map[string]any)) {
	if len(trimmed) > maxMCPStdioLineBytes {
		sendMCPParseError(send)
		return
	}
	var req jsonRPCRequest
	if err := json.Unmarshal([]byte(trimmed), &req); err != nil {
		sendMCPParseError(send)
		return
	}

	// JSON-RPC 2.0 notifications (no id, e.g. notifications/initialized) receive no reply.
	if len(req.ID) == 0 || string(req.ID) == "null" {
		return
	}
	var idVal any
	_ = json.Unmarshal(req.ID, &idVal)

	switch req.Method {
	case "initialize":
		protoVer := "2024-11-05"
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if len(req.Params) > 0 && json.Unmarshal(req.Params, &p) == nil && strings.TrimSpace(p.ProtocolVersion) != "" {
			protoVer = strings.TrimSpace(p.ProtocolVersion)
		}
		send(map[string]any{
			"jsonrpc": "2.0",
			"id":      idVal,
			"result": map[string]any{
				"protocolVersion": protoVer,
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo": map[string]any{
					"name":    "feishu-oncall",
					"version": manifestVersionString(),
				},
			},
		})

	case "ping":
		send(map[string]any{
			"jsonrpc": "2.0",
			"id":      idVal,
			"result":  map[string]any{},
		})

	case "tools/list":
		send(map[string]any{
			"jsonrpc": "2.0",
			"id":      idVal,
			"result":  map[string]any{"tools": mcpToolSpecsFromManifest()},
		})

	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if len(req.Params) > 0 {
			_ = json.Unmarshal(req.Params, &p)
		}
		if strings.TrimSpace(p.Name) == "" {
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      idVal,
				"result": map[string]any{
					"isError": true,
					"content": []map[string]any{{"type": "text", "text": "tool name is required"}},
				},
			})
			return
		}
		args := p.Arguments
		if len(args) == 0 {
			args = json.RawMessage(`{}`)
		}
		resp, err := callUDSRPC(sockPath, udsRPCRequest{
			Method:    "tools/call",
			Name:      strings.TrimSpace(p.Name),
			Arguments: args,
		})
		if err != nil {
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      idVal,
				"result": map[string]any{
					"isError": true,
					"content": []map[string]any{{"type": "text", "text": err.Error()}},
				},
			})
			return
		}
		if !resp.OK {
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      idVal,
				"result": map[string]any{
					"isError": true,
					"content": []map[string]any{{"type": "text", "text": nonEmpty(resp.Error, "tool call failed")}},
				},
			})
			return
		}
		send(map[string]any{
			"jsonrpc": "2.0",
			"id":      idVal,
			"result": map[string]any{
				"content": []map[string]any{{"type": "text", "text": resp.Text}},
			},
		})

	default:
		send(map[string]any{
			"jsonrpc": "2.0",
			"id":      idVal,
			"error":   map[string]any{"code": -32601, "message": "Method not found: " + req.Method},
		})
	}
}
