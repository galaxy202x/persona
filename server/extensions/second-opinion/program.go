//persona:layer application
package secondopinion

import (
	"bytes"
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

//go:embed manifest.json
var Manifest []byte

//go:embed locales prompts
var resources embed.FS

const (
	tool                         = "secondopinion_review"
	SecondOpinionBlockingFound   = "blocking_found"
	SecondOpinionNoBlockingFound = "no_blocking_found"
	FindingSeverityBlocking      = "blocking"
	FindingSeverityConcern       = "concern"
	FindingSeverityNote          = "note"

	maxToolArgsBytes    = 64 << 10
	maxReviewIDBytes    = 128
	maxContextFiles     = 8
	maxContextFileBytes = 512
)

// errUnusableReply marks a model reply that is not a complete review (cut off at its output limit, or not the
// review JSON). The HTTP route answers it with 422 so the host can tell it from an unavailable reviewer (#34734).
var (
	errUnusableReply  = errors.New("reviewer reply is not a complete review")
	errTruncatedReply = fmt.Errorf("%w: reply reached its output limit", errUnusableReply)
)

type request struct {
	Kind         string   `json:"kind"`
	PlanID       string   `json:"plan_id,omitempty"`
	TodoID       string   `json:"todo_id,omitempty"`
	Focus        string   `json:"focus,omitempty"`
	ContextFiles []string `json:"context_files,omitempty"`
	ForceRefresh bool     `json:"force_refresh,omitempty"`
}

func validReviewID(id string) bool {
	return len(id) > 0 && len(id) <= maxReviewIDBytes && strings.TrimSpace(id) != "" && !strings.ContainsAny(id, "\x00\r\n")
}

func validContextFiles(paths []string) bool {
	if len(paths) > maxContextFiles {
		return false
	}
	for i, path := range paths {
		if len(path) == 0 || len(path) > maxContextFileBytes || !fs.ValidPath(path) || path == "." ||
			strings.ContainsAny(path, "\x00\r\n\\:") || slices.Contains(paths[:i], path) {
			return false
		}
	}
	return true
}

func (input request) valid() bool {
	if !validContextFiles(input.ContextFiles) {
		return false
	}
	switch input.Kind {
	case "plan":
		return validReviewID(input.PlanID) && input.TodoID == ""
	case "decision":
		return validReviewID(input.TodoID) && input.PlanID == ""
	default:
		return false
	}
}

type quota struct {
	Used     int       `json:"used"`
	Limit    int       `json:"limit"`
	ResetsAt time.Time `json:"resets_at"`
}

type response struct {
	OpinionID      string                   `json:"opinion_id"`
	Kind           string                   `json:"kind"`
	PlanID         string                   `json:"plan_id,omitempty"`
	TodoID         string                   `json:"todo_id,omitempty"`
	Outcome        string                   `json:"outcome"`
	Summary        string                   `json:"summary"`
	Findings       []finding                `json:"findings"`
	UncoveredScope []string                 `json:"uncovered_scope"`
	ContentHash    string                   `json:"content_hash"`
	ReportMarkdown string                   `json:"report_markdown"`
	Provider       string                   `json:"provider"`
	Model          string                   `json:"model"`
	Cached         bool                     `json:"cached"`
	AdvisoryOnly   bool                     `json:"advisory_only"`
	ContextFiles   []wire.ReviewFileReceipt `json:"context_files,omitempty"`
	Quota          quota                    `json:"quota"`
}

func (input request) report(result wire.ReviewRunResult, lang string) (response, error) {
	lang = language(lang)
	if string(result.Snapshot.Kind) != input.Kind || strings.TrimSpace(result.Snapshot.ContentHash) == "" {
		return response{}, errors.New("incomplete review")
	}
	if result.Truncated {
		return response{}, errTruncatedReply
	}
	outcome, summary, findings, uncovered, err := parseModelReview(result.Text, lang)
	if err != nil {
		return response{}, fmt.Errorf("%w: %w", errUnusableReply, err)
	}
	var id [12]byte
	rand.Read(id[:])
	return response{
		OpinionID: "so_" + hex.EncodeToString(id[:]), Kind: input.Kind, PlanID: input.PlanID, TodoID: input.TodoID,
		Outcome: outcome, Summary: summary, Findings: findings, UncoveredScope: uncovered, AdvisoryOnly: true,
		ContentHash: result.Snapshot.ContentHash, ContextFiles: result.Snapshot.Files, Provider: result.Provider, Model: result.Model,
		Quota:          quota{result.Used, result.Limit, result.ResetsAt},
		ReportMarkdown: renderReportMarkdown(outcome, summary, findings, uncovered, result.Snapshot.Files, result.Provider, result.Model, lang),
	}, nil
}

type service struct {
	hub  *ext.Hub
	lang string
}

func (svc *service) call(ctx context.Context, call wire.MCPToolCallParams) (wire.MCPToolCallResult, error) {
	if len(call.Args) > maxToolArgsBytes {
		return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid_params", Message: "invalid review request"}
	}
	var input request
	decoder := json.NewDecoder(bytes.NewReader(call.Args))
	decoder.DisallowUnknownFields()
	if call.Contribution != tool || decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF || !input.valid() {
		return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid_params", Message: "invalid review request"}
	}
	if strings.TrimSpace(string(call.ReviewTicket)) == "" || svc.hub == nil {
		return wire.MCPToolCallResult{}, &ext.Error{Code: "permission_denied", Message: "review requires a live, authorized request"}
	}
	if err := ctx.Err(); err != nil {
		return wire.MCPToolCallResult{}, err
	}
	lang := language(svc.lang)
	if info, err := svc.hub.RuntimeInfo(ctx); err == nil {
		if live, ok := explicitLanguage(info.Locale); ok {
			lang = live
		}
	} else if ctx.Err() != nil {
		return wire.MCPToolCallResult{}, ctx.Err()
	}
	instructions := buildSystemPrompt(input.Kind, lang)
	result, err := svc.hub.RunReview(ctx, wire.ReviewRunParams{Ticket: call.ReviewTicket, Instructions: instructions, MaxOutputTokens: 16384})
	if err != nil {
		return wire.MCPToolCallResult{}, redactTicketError(err, string(call.ReviewTicket))
	}
	report, err := input.report(result, lang)
	if err != nil {
		return wire.MCPToolCallResult{}, reportRPCError(err)
	}
	raw, err := json.Marshal(report)
	return wire.MCPToolCallResult{Text: string(raw)}, err
}

func reportRPCError(err error) error {
	switch {
	case errors.Is(err, errTruncatedReply):
		return &ext.Error{Code: "review_truncated", Message: err.Error()}
	case errors.Is(err, errUnusableReply):
		return &ext.Error{Code: "review_incomplete", Message: err.Error()}
	default:
		return &ext.Error{Code: "review_unavailable", Message: err.Error()}
	}
}

func redactTicketError(err error, ticket string) error {
	if err == nil || ticket == "" {
		return err
	}
	var rpcErr *ext.Error
	if errors.As(err, &rpcErr) {
		msgHas := strings.Contains(rpcErr.Message, ticket)
		dataHas := bytes.Contains(rpcErr.Data, []byte(ticket))
		if !msgHas && !dataHas {
			return err
		}
		sanitized := &ext.Error{
			Code:    rpcErr.Code,
			Message: strings.ReplaceAll(rpcErr.Message, ticket, "[redacted]"),
		}
		if len(rpcErr.Data) > 0 {
			if dataHas {
				replaced := bytes.ReplaceAll(rpcErr.Data, []byte(ticket), []byte("[redacted]"))
				if json.Valid(replaced) {
					sanitized.Data = replaced
				}
			} else {
				sanitized.Data = bytes.Clone(rpcErr.Data)
			}
		}
		return sanitized
	}
	if strings.Contains(err.Error(), ticket) {
		return errors.New(strings.ReplaceAll(err.Error(), ticket, "[redacted]"))
	}
	return err
}

func Program() ext.Program {
	svc := new(service)
	return ext.Program{ID: "second-opinion", Version: "1.0.0", Manifest: Manifest, HTTP: routes(),
		Init: func(_ context.Context, init *ext.Init, hub *ext.Hub) (map[string]any, error) {
			var locale string
			if init != nil {
				locale = init.Hub.Locale
			}
			svc.hub, svc.lang = hub, language(locale)
			return nil, nil
		},
		Namespaces: map[string]ext.Handler{ext.MCPToolsNamespace: ext.Methods{"call": ext.Method(svc.call)}.For(tool)},
	}
}

func removeStaleSocket(socket string) error {
	info, err := os.Lstat(socket)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("extension HTTP socket path %q is not a socket", socket)
	}
	if err := os.Remove(socket); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func Run(ctx context.Context, _ string) error {
	if len(os.Args) > 1 && os.Args[1] == "manifest" {
		_, err := os.Stdout.Write(Manifest)
		return err
	}
	socket := ext.Env().Socket
	if socket == "" {
		return errors.New("missing extension HTTP socket")
	}
	// Keep signal trapping active until HTTP shutdown drain finishes; only cancel the child context on shutdown.
	sigCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	return run(sigCtx, os.Stdin, os.Stdout, socket, Program())
}

func run(ctx context.Context, in io.Reader, out io.Writer, socket string, program ext.Program) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := removeStaleSocket(socket); err != nil {
		return err
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	serveHTTP, err := ext.BindHTTP(runCtx, socket, program.HTTP)
	if err != nil {
		return err
	}
	return coordinateRun(runCtx, cancel, serveHTTP, func(ctx context.Context) error {
		return ext.Serve(ctx, in, out, program)
	})
}

func coordinateRun(runCtx context.Context, cancel context.CancelFunc, serveHTTP func() error, serveRPC func(context.Context) error) error {
	httpDone := make(chan error, 1)
	go func() {
		httpDone <- serveHTTP()
		cancel()
	}()
	rpcDone := make(chan error, 1)
	go func() {
		rpcDone <- serveRPC(runCtx)
	}()
	var rpcErr error
	select {
	case <-runCtx.Done():
	case rpcErr = <-rpcDone:
		if errors.Is(rpcErr, io.EOF) {
			rpcErr = nil
		}
	}
	cancel()
	httpErr := <-httpDone
	if rpcErr == nil {
		select {
		case err := <-rpcDone:
			if !errors.Is(err, io.EOF) {
				rpcErr = err
			}
		default:
		}
	}
	return errors.Join(rpcErr, httpErr)
}
