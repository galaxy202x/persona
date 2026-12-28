// Package mcpserver provides the stdio JSON-RPC 2.0 server for project-hub mcp.
//
// Security boundary: this package physically avoids importing internal/hub, net/http, or Persona SDK networking modules,
// holds no Hub tokens, makes no network requests, and only reads/writes local
// state.json and usage.json inside dataDir under a cross-process file lock, exposing strictly 5 reversible non-destructive local tools.
package mcpserver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"
)

const (
	// ProtocolVersion is the MCP protocol version implemented by this server (matching the official spaces extension).
	ProtocolVersion = "2025-06-18"
	// ServerName is the MCP server identifier matching manifest contributes.mcp_servers[0].id.
	ServerName = "projecthub"
	// ServerVersion must match the version in persona-extension.json (enforced by unit tests).
	ServerVersion = "0.9.0"
)

const (
	codeParse          = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
	codeInternal       = -32603
)

// maxLineBytes caps single-line JSON-RPC messages to prevent newline-free malicious streams from exhausting memory.
const maxLineBytes = 8 << 20

// Spec describes a local pre-approved stdio MCP server operation (contributes.mcp_servers).
type Spec struct {
	Name        string
	Description string
	Idempotent  bool
	InputSchema func() map[string]any
	Run         func(dir string, now time.Time, raw json.RawMessage) (any, error)
}

var table = []Spec{
	{
		Name:        "canvas_link",
		Description: "批量更新或清除工作台画布上的已有会话父子关系与展示标题（可逆非破坏性本地整理，不修改业务活跃时间、不删除节点、不启动或中断 Agent）。items 为 1–32 项数组（兼容 JSON 字符串），每项必填 machine、session，可选 title、parent_key（传空串 \"\" 清除父子关系）。",
		Idempotent:  true,
		InputSchema: canvasLinkSchema,
		Run:         runCanvasLink,
	},
	{
		Name:        "local_project",
		Description: "创建或更新本地工作台项目的非破坏性档案、工作目录、原则路径与配置（action 仅支持 create/update；status 仅支持 active/paused）。物理不支持 archive、delete、remove、locked、autonomous 等破坏性或越权操作。",
		Idempotent:  true,
		InputSchema: localProjectSchema,
		Run:         runLocalProject,
	},
	{
		Name:        "local_record",
		Description: "向工作台本地项目新增或以 replace 可逆替代沉淀记录（column 支持 decisions、metrics、facts、pinned、explainers、stage）。物理不支持反写原生知识库或删除记录。",
		Idempotent:  false,
		InputSchema: localRecordSchema,
		Run:         runLocalRecord,
	},
	{
		Name:        "local_target",
		Description: "向工作台本地项目新增或更新可测指标（支持单项或 targets 数组最多 16 项 upsert；status 支持 improving/on_track/at_risk/achieved；command 仅记录提示不执行）。物理不支持删除指标。",
		Idempotent:  true,
		InputSchema: localTargetSchema,
		Run:         runLocalTarget,
	},
	{
		Name:        "local_prefs",
		Description: "保存工作台本地视图偏好（last_subview、topology_mode、canvas_filter、canvas_zoom）到独立 usage.json，绝不触碰 state.json。",
		Idempotent:  true,
		InputSchema: localPrefsSchema,
		Run:         runLocalPrefs,
	},
}

// Tools returns a copy of all local tools exposed by this server.
func Tools() []Spec {
	return slices.Clone(table)
}

// ToolNames returns all short tool names exposed by this server in a fixed order.
func ToolNames() []string {
	out := make([]string, 0, len(table))
	for _, t := range table {
		out = append(out, t.Name)
	}
	return out
}

// Serve reads JSON-RPC 2.0 requests line by line from in and writes responses to out until EOF or ctx cancellation.
func Serve(ctx context.Context, in io.Reader, out io.Writer, dir string, now func() time.Time) error {
	if now == nil {
		now = time.Now
	}
	r := bufio.NewReaderSize(in, 64<<10)
	s := &server{dir: dir, now: now}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, err := readBoundedLine(r, maxLineBytes)
		if len(bytes.TrimSpace(line)) > 0 {
			if reply := s.handle(line); reply != nil {
				if _, werr := out.Write(append(reply, '\n')); werr != nil {
					return werr
				}
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func readBoundedLine(r *bufio.Reader, limit int) ([]byte, error) {
	var buf []byte
	for {
		frag, err := r.ReadSlice('\n')
		if len(buf)+len(frag) > limit {
			return nil, fmt.Errorf("JSON-RPC message exceeds %d bytes", limit)
		}
		buf = append(buf, frag...)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return buf, err
		}
	}
}

type server struct {
	dir string
	now func() time.Time
}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  *string         `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (s *server) handle(line []byte) []byte {
	var req request
	if err := json.Unmarshal(line, &req); err != nil {
		var syn *json.SyntaxError
		if errors.As(err, &syn) {
			return encodeReply(nil, nil, &rpcError{Code: codeParse, Message: "Parse error"})
		}
		return encodeReply(answerID(req.ID), nil, &rpcError{Code: codeInvalidRequest, Message: "Invalid Request"})
	}
	if !validID(req.ID) {
		return encodeReply(nil, nil, &rpcError{Code: codeInvalidRequest, Message: "Invalid Request"})
	}
	if req.JSONRPC != "2.0" || req.Method == nil {
		return encodeReply(req.ID, nil, &rpcError{Code: codeInvalidRequest, Message: "Invalid Request"})
	}
	// Messages without an id are JSON-RPC notifications (such as notifications/initialized) and receive no response.
	if len(bytes.TrimSpace(req.ID)) == 0 {
		return nil
	}
	result, rerr := s.dispatch(*req.Method, req.Params)
	return encodeReply(req.ID, result, rerr)
}

func validID(raw json.RawMessage) bool {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 {
		return true
	}
	switch c := t[0]; {
	case c == '"', c == '-', c >= '0' && c <= '9', c == 'n':
		return true
	}
	return false
}

func answerID(raw json.RawMessage) json.RawMessage {
	if validID(raw) {
		return raw
	}
	return nil
}

func (s *server) dispatch(method string, params json.RawMessage) (any, *rpcError) {
	switch method {
	case "initialize":
		return initResult(), nil
	case "ping":
		return struct{}{}, nil
	case "tools/list":
		return toolListResult(), nil
	case "tools/call":
		return s.callTool(params)
	default:
		return nil, &rpcError{Code: codeMethodNotFound, Message: "Method not found: " + method}
	}
}

func encodeReply(id json.RawMessage, result any, rerr *rpcError) []byte {
	if len(bytes.TrimSpace(id)) == 0 {
		id = json.RawMessage("null")
	}
	resp := response{JSONRPC: "2.0", ID: id, Error: rerr}
	if rerr == nil {
		data, err := json.Marshal(result)
		if err != nil {
			resp.Error = &rpcError{Code: codeInternal, Message: "Internal error: " + err.Error()}
		} else {
			resp.Result = data
		}
	}
	out, _ := json.Marshal(resp)
	return out
}

func initResult() map[string]any {
	return map[string]any{
		"protocolVersion": ProtocolVersion,
		"capabilities":    map[string]any{"tools": map[string]any{}},
		"serverInfo":      map[string]any{"name": ServerName, "version": ServerVersion},
	}
}

type toolInfo struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations map[string]any `json:"annotations"`
}

func toolListResult() map[string]any {
	infos := make([]toolInfo, 0, len(table))
	for _, t := range table {
		infos = append(infos, toolInfo{
			Name:        t.Name,
			Description: t.Description,
			InputSchema: t.InputSchema(),
			Annotations: map[string]any{
				"readOnlyHint":    false,
				"destructiveHint": false,
				"idempotentHint":  t.Idempotent,
				"openWorldHint":   false,
			},
		})
	}
	return map[string]any{"tools": infos}
}

type callParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type textContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type callResult struct {
	Content           []textContent   `json:"content"`
	StructuredContent json.RawMessage `json:"structuredContent,omitempty"`
	IsError           bool            `json:"isError"`
}

func (s *server) callTool(params json.RawMessage) (any, *rpcError) {
	var p callParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &rpcError{Code: codeInvalidParams, Message: "Invalid params: " + err.Error()}
	}
	idx := slices.IndexFunc(table, func(t Spec) bool { return t.Name == p.Name })
	if idx < 0 {
		return nil, &rpcError{Code: codeInvalidParams, Message: "Unknown tool: " + p.Name}
	}
	v, err := table[idx].Run(s.dir, s.now().UTC(), p.Arguments)
	if err != nil {
		return callResult{
			Content: []textContent{{Type: "text", Text: err.Error()}},
			IsError: true,
		}, nil
	}
	data, err := json.Marshal(v)
	if err != nil {
		return nil, &rpcError{Code: codeInternal, Message: "Internal error: " + err.Error()}
	}
	return callResult{
		Content:           []textContent{{Type: "text", Text: string(data)}},
		StructuredContent: data,
	}, nil
}
