//persona:layer application
package webpublishing

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

//go:embed manifest.json
var Manifest []byte

//go:embed locales
var resources embed.FS

func resource(name string) []byte {
	data, err := resources.ReadFile(name)
	if err != nil {
		panic(err)
	}
	return data
}

var Locales = map[string][]byte{
	"en": resource("locales/en.json"), "zh-Hans": resource("locales/zh-Hans.json"), "ja": resource("locales/ja.json"),
}

const (
	maxRenderBodyBytes  = 4 << 20   // 4 MiB
	maxPublishArgsBytes = 16 << 20  // 16 MiB
	maxReviewArgsBytes  = 64 << 10  // 64 KiB
	maxStateKeyBytes    = 128       // schema state key/prefix bound
	maxStateValueBytes  = 256 << 10 // 256 KiB compacted JSON value bound
	maxIdentifierBytes  = 256
	maxJSONDepth        = 128
	maxJSONTokens       = 1 << 20 // bounds validation work and decoded elements for bounded bodies
	maxRenderReviews    = 16384
	maxRenderComments   = 65536
	maxRenderEvents     = 65536
	rpcErrorGrace       = 100 * time.Millisecond // lets a concurrent RPC error land without waiting on a blocked stdin read
)

var renderCollectionLimits = map[string]int{
	"reviews":  maxRenderReviews,
	"comments": maxRenderComments,
	"events":   maxRenderEvents,
}

type jsonValidationBudget struct {
	tokens           int
	maxTokens        int
	collectionLimits map[string]int
}

func (b *jsonValidationBudget) spend() error {
	if b == nil {
		return nil
	}
	b.tokens++
	if b.maxTokens > 0 && b.tokens > b.maxTokens {
		return errors.New("JSON value count exceeds limit")
	}
	return nil
}

type fromViewArgs struct {
	ID      *string `json:"id,omitempty"`
	Version *int64  `json:"version,omitempty"`
}

type publishArgs struct {
	Action              string          `json:"action,omitempty"`
	Title               string          `json:"title,omitempty"`
	Summary             string          `json:"summary,omitempty"`
	HTML                string          `json:"html,omitempty"`
	SourcePath          string          `json:"source_path,omitempty"`
	Machine             string          `json:"machine,omitempty"`
	FromView            *fromViewArgs   `json:"from_view,omitempty"`
	TargetArtifactID    string          `json:"target_artifact_id,omitempty"`
	DraftID             string          `json:"draft_id,omitempty"`
	NetworkLevel        string          `json:"network_level,omitempty"`
	DownloadsPolicy     string          `json:"downloads_policy,omitempty"`
	SuggestedExpiryDays *int            `json:"suggested_expiry_days,omitempty"`
	Note                string          `json:"note,omitempty"`
	Scope               string          `json:"scope,omitempty"`
	Key                 *string         `json:"key,omitempty"`
	Value               json.RawMessage `json:"value,omitempty"`
	IfMatch             *int64          `json:"if_match,omitempty"`
	Prefix              string          `json:"prefix,omitempty"`
	Limit               *int            `json:"limit,omitempty"`
	Cursor              string          `json:"cursor,omitempty"`
	IncludeValues       bool            `json:"include_values,omitempty"`
	Enabled             *bool           `json:"enabled,omitempty"`
}

const (
	publish  = "webpublishing_publish"
	shares   = "webpublishing_shares_list"
	comments = "webpublishing_comments_get"
)

type publishPlan struct {
	Action      string `json:"action"`
	GuestAppend string `json:"guest_append,omitempty"`
}

func keySet(keys ...string) map[string]struct{} {
	set := make(map[string]struct{}, len(keys))
	for _, k := range keys {
		set[k] = struct{}{}
	}
	return set
}

var (
	publishAllowedKeys = keySet(
		"action", "title", "summary", "html", "source_path", "machine", "from_view",
		"target_artifact_id", "draft_id", "network_level", "downloads_policy",
		"suggested_expiry_days", "note", "scope", "key", "value", "if_match",
		"prefix", "limit", "cursor", "include_values", "enabled",
	)
	fromViewAllowedKeys = keySet("id", "version")
	publishNestedKeys   = map[string]map[string]struct{}{
		"from_view": fromViewAllowedKeys,
	}
	sharesAllowedKeys   = keySet("source_machine", "source_session", "include_revoked")
	commentsAllowedKeys = keySet("id", "section_key", "include_comments")
)

func validateJSONObject(raw []byte, maxDepth int, allowedKeys map[string]struct{}, nestedAllowed map[string]map[string]struct{}, budget *jsonValidationBudget) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if err := budget.spend(); err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return errors.New("arguments must be a JSON object")
	}
	if err := validateObjectBody(dec, 1, maxDepth, allowedKeys, nestedAllowed, 0, budget); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("unexpected data after the arguments object")
	}
	return nil
}

func validateObjectBody(dec *json.Decoder, depth, maxDepth int, allowedKeys map[string]struct{}, nestedAllowed map[string]map[string]struct{}, maxMembers int, budget *jsonValidationBudget) error {
	if depth > maxDepth {
		return errors.New("JSON nesting depth exceeds limit")
	}
	var firstKey string
	var seen map[string]struct{}
	members := 0
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		if err := budget.spend(); err != nil {
			return err
		}
		key, ok := tok.(string)
		if !ok {
			return errors.New("invalid JSON object key")
		}
		members++
		if maxMembers > 0 && members > maxMembers {
			return errors.New("JSON collection exceeds limit")
		}
		if members == 1 {
			firstKey = key
		} else {
			if seen == nil {
				seen = make(map[string]struct{}, 4)
				seen[firstKey] = struct{}{}
			}
			if _, dup := seen[key]; dup {
				return fmt.Errorf("duplicate key %q", key)
			}
			seen[key] = struct{}{}
		}
		if allowedKeys != nil {
			if _, ok := allowedKeys[key]; !ok {
				return fmt.Errorf("unknown field %q", key)
			}
		}
		var childAllowed map[string]struct{}
		if nestedAllowed != nil {
			childAllowed = nestedAllowed[key]
		}
		childLimit := 0
		if depth == 1 && budget != nil && budget.collectionLimits != nil {
			for limitKey, limit := range budget.collectionLimits {
				if strings.EqualFold(limitKey, key) {
					childLimit = limit
					break
				}
			}
		}
		if err := validateJSONValue(dec, depth+1, maxDepth, childAllowed, childLimit, budget); err != nil {
			return err
		}
	}
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if err := budget.spend(); err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '}' {
		return errors.New("expected closing object delimiter")
	}
	return nil
}

func validateJSONValue(dec *json.Decoder, depth, maxDepth int, allowedKeys map[string]struct{}, maxItems int, budget *jsonValidationBudget) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if err := budget.spend(); err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		return validateObjectBody(dec, depth, maxDepth, allowedKeys, nil, maxItems, budget)
	case '[':
		if depth > maxDepth {
			return errors.New("JSON nesting depth exceeds limit")
		}
		items := 0
		for dec.More() {
			items++
			if maxItems > 0 && items > maxItems {
				return errors.New("JSON collection exceeds limit")
			}
			if err := validateJSONValue(dec, depth+1, maxDepth, nil, 0, budget); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil {
			return err
		}
		if err := budget.spend(); err != nil {
			return err
		}
		endDelim, ok := end.(json.Delim)
		if !ok || endDelim != ']' {
			return errors.New("expected closing array delimiter")
		}
		return nil
	default:
		return errors.New("unexpected JSON delimiter")
	}
}

func decode(raw []byte, target any, allowedKeys map[string]struct{}, nestedAllowed map[string]map[string]struct{}) error {
	if err := validateJSONObject(raw, maxJSONDepth, allowedKeys, nestedAllowed, &jsonValidationBudget{maxTokens: maxJSONTokens}); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("unexpected data after the arguments object")
	}
	return nil
}

func hasUnsafeControlOrBidi(s string) bool {
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if (r == utf8.RuneError && size == 1) || isUnsafeReviewRune(r) {
			return true
		}
		i += size
	}
	return false
}

func validStateKey(key string) bool {
	return key != "" && validStateKeyChars(key)
}

func validStateKeyChars(s string) bool {
	if len(s) > maxStateKeyBytes || strings.Contains(s, "..") {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '.', c == '_', c == ':', c == '/', c == '-':
		default:
			return false
		}
	}
	return true
}

func validPublishAction(action string) bool {
	switch action {
	case "publish", "list", "withdraw", "unpublish", "state_list", "state_get", "state_set", "state_delete", "guest_append":
		return true
	default:
		return false
	}
}

func validatePublishArgs(args publishArgs, action string) error {
	if !validPublishAction(action) {
		return fmt.Errorf("web_publish: invalid action %q", action)
	}
	if args.SuggestedExpiryDays != nil {
		switch *args.SuggestedExpiryDays {
		case 0, 1, 7, 30:
		default:
			return errors.New("web_publish: suggested_expiry_days must be 1, 7, 30, or 0 (long-term)")
		}
	}
	if args.NetworkLevel != "" {
		switch args.NetworkLevel {
		case "offline", "standard", "open":
		default:
			return fmt.Errorf("web_publish: invalid network_level %q", args.NetworkLevel)
		}
	}
	if args.DownloadsPolicy != "" {
		switch args.DownloadsPolicy {
		case "allow", "deny":
		default:
			return fmt.Errorf("web_publish: invalid downloads_policy %q", args.DownloadsPolicy)
		}
	}
	if args.Scope != "" {
		switch args.Scope {
		case "mine", "public-read", "guest-append":
		default:
			return fmt.Errorf("web_publish: invalid scope %q", args.Scope)
		}
		if action == "state_set" && args.Scope == "guest-append" {
			return errors.New("web_publish: guest-append scope is read and delete only")
		}
	}
	if args.IfMatch != nil && *args.IfMatch < 0 {
		return errors.New("web_publish: if_match must be non-negative")
	}
	if args.Limit != nil && (*args.Limit < 1 || *args.Limit > 100) {
		return errors.New("web_publish: limit must be between 1 and 100")
	}
	if args.Key != nil && !validStateKey(*args.Key) {
		return errors.New("web_publish: invalid state key")
	}
	if args.Prefix != "" && !validStateKeyChars(args.Prefix) {
		return errors.New("web_publish: invalid state prefix")
	}
	if len(args.Value) > 0 {
		var compact bytes.Buffer
		if err := json.Compact(&compact, args.Value); err != nil {
			return errors.New("web_publish: value must be valid JSON")
		}
		if compact.Len() > maxStateValueBytes {
			return errors.New("web_publish: value exceeds 256 KiB limit")
		}
	}
	if args.FromView != nil && (args.FromView.ID != nil || args.FromView.Version != nil) {
		if args.FromView.ID == nil || strings.TrimSpace(*args.FromView.ID) == "" ||
			len(strings.TrimSpace(*args.FromView.ID)) > maxIdentifierBytes ||
			hasUnsafeControlOrBidi(*args.FromView.ID) {
			return errors.New("web_publish: from_view requires a valid non-empty id")
		}
		if args.FromView.Version == nil || *args.FromView.Version < 1 {
			return errors.New("web_publish: from_view requires a positive version")
		}
	}
	for _, field := range []struct {
		name  string
		value string
	}{
		{"target_artifact_id", args.TargetArtifactID},
		{"draft_id", args.DraftID},
		{"machine", args.Machine},
		{"source_path", args.SourcePath},
		{"cursor", args.Cursor},
	} {
		if field.value != "" && hasUnsafeControlOrBidi(field.value) {
			return fmt.Errorf("web_publish: %s contains disallowed control characters", field.name)
		}
	}
	if action == "publish" {
		sources := 0
		for _, present := range []bool{strings.TrimSpace(args.HTML) != "", strings.TrimSpace(args.SourcePath) != "", args.FromView != nil} {
			if present {
				sources++
			}
		}
		if sources != 1 {
			return errors.New("web_publish: specify exactly one of html, source_path, or from_view")
		}
	}
	return nil
}

func validateOptionalIdentifier(name, value string) error {
	if value == "" {
		return nil
	}
	if len(value) > maxIdentifierBytes {
		return fmt.Errorf("%s exceeds maximum length", name)
	}
	if hasUnsafeControlOrBidi(value) {
		return fmt.Errorf("%s contains disallowed control characters", name)
	}
	return nil
}

func prepare(call wire.MCPToolCallParams) (any, error) {
	switch call.Contribution {
	case publish:
		if len(call.Args) > maxPublishArgsBytes {
			return nil, errors.New("web_publish: arguments exceed maximum size")
		}
		var args publishArgs
		if err := decode(call.Args, &args, publishAllowedKeys, publishNestedKeys); err != nil {
			return nil, err
		}
		plan := publishPlan{Action: args.Action}
		if plan.Action == "" {
			plan.Action = "publish"
		}
		if args.Enabled != nil {
			plan.GuestAppend = "off"
			if *args.Enabled {
				plan.GuestAppend = "on"
			}
		}
		if err := validatePublishArgs(args, plan.Action); err != nil {
			return nil, err
		}
		return plan, nil
	case shares:
		if len(call.Args) > maxReviewArgsBytes {
			return nil, errors.New("arguments exceed maximum size")
		}
		var query struct {
			SourceMachine  string `json:"source_machine"`
			SourceSession  string `json:"source_session"`
			IncludeRevoked bool   `json:"include_revoked"`
		}
		if err := decode(call.Args, &query, sharesAllowedKeys, nil); err != nil {
			return nil, err
		}
		query.SourceMachine = strings.TrimSpace(query.SourceMachine)
		query.SourceSession = strings.TrimSpace(query.SourceSession)
		if err := validateOptionalIdentifier("source_machine", query.SourceMachine); err != nil {
			return nil, err
		}
		if err := validateOptionalIdentifier("source_session", query.SourceSession); err != nil {
			return nil, err
		}
		return query, nil
	case comments:
		if len(call.Args) > maxReviewArgsBytes {
			return nil, errors.New("arguments exceed maximum size")
		}
		var query struct {
			ID              string `json:"id"`
			SectionKey      string `json:"section_key"`
			IncludeComments bool   `json:"include_comments"`
		}
		query.IncludeComments = true
		if err := decode(call.Args, &query, commentsAllowedKeys, nil); err != nil {
			return nil, err
		}
		query.ID = strings.TrimSpace(query.ID)
		query.SectionKey = strings.TrimSpace(query.SectionKey)
		if query.ID == "" {
			return nil, errors.New("id is required")
		}
		if err := validateOptionalIdentifier("id", query.ID); err != nil {
			return nil, err
		}
		if err := validateOptionalIdentifier("section_key", query.SectionKey); err != nil {
			return nil, err
		}
		return query, nil
	}
	return nil, errors.New("unknown contribution")
}

func call(ctx context.Context, params wire.MCPToolCallParams) (wire.MCPToolCallResult, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return wire.MCPToolCallResult{}, err
		}
	}
	if len(params.Args) == 0 {
		params.Args = wire.MCPToolArguments(`{}`)
	}
	plan, err := prepare(params)
	if err != nil {
		return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid_params", Message: err.Error()}
	}
	raw, err := json.Marshal(plan)
	return wire.MCPToolCallResult{Text: string(raw)}, err
}

func decodeRenderBody(out http.ResponseWriter, req *http.Request, target any) error {
	body := req.Body
	if body == nil {
		body = http.NoBody
	}
	raw, err := io.ReadAll(http.MaxBytesReader(out, body, maxRenderBodyBytes))
	if err != nil {
		return err
	}
	if err := validateJSONObject(raw, maxJSONDepth, nil, nil, &jsonValidationBudget{maxTokens: maxJSONTokens, collectionLimits: renderCollectionLimits}); err != nil {
		return err
	}
	return json.Unmarshal(raw, target)
}

func writeRenderDecodeError(out http.ResponseWriter, err error) {
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		out.WriteHeader(http.StatusRequestEntityTooLarge)
		return
	}
	out.WriteHeader(http.StatusBadRequest)
}

func render(out http.ResponseWriter, req *http.Request) {
	if req == nil || req.URL == nil {
		out.WriteHeader(http.StatusBadRequest)
		return
	}
	switch req.URL.Path {
	case "/shares", "/comments", "/summary":
	default:
		out.WriteHeader(http.StatusNotFound)
		return
	}
	if req.Method != http.MethodPost {
		out.Header().Set("Allow", http.MethodPost)
		out.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if err := req.Context().Err(); err != nil {
		out.WriteHeader(http.StatusRequestTimeout)
		return
	}
	var text string
	switch req.URL.Path {
	case "/shares":
		var result reviewsListResult
		if err := decodeRenderBody(out, req, &result); err != nil {
			writeRenderDecodeError(out, err)
			return
		}
		text = formatReviewSharesList(result)
	case "/comments", "/summary":
		var result reviewsGetResult
		if err := decodeRenderBody(out, req, &result); err != nil {
			writeRenderDecodeError(out, err)
			return
		}
		text = formatReviewCommentsGet(result, req.URL.Path == "/comments")
	}
	payload, err := json.Marshal(text)
	if err != nil {
		out.WriteHeader(http.StatusInternalServerError)
		return
	}
	out.Header().Set("Content-Type", "application/json")
	_, _ = out.Write(append(payload, '\n'))
}

func Program() ext.Program {
	return ext.Program{ID: "web-publishing", Version: "1.0.0", Manifest: Manifest, HTTP: http.HandlerFunc(render),
		Namespaces: map[string]ext.Handler{ext.MCPToolsNamespace: ext.Methods{"call": ext.Method(call)}.For(publish, shares, comments)}}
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
	if ctx == nil {
		ctx = context.Background()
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
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(socket) == "" {
		return errors.New("missing extension HTTP socket")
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
	rpcReceived := false
	select {
	case <-runCtx.Done():
	case rpcErr = <-rpcDone:
		rpcReceived = true
		if errors.Is(rpcErr, io.EOF) {
			rpcErr = nil
		}
	}
	cancel()
	httpErr := <-httpDone
	if !rpcReceived && rpcErr == nil {
		timer := time.NewTimer(rpcErrorGrace)
		select {
		case err := <-rpcDone:
			timer.Stop()
			if !errors.Is(err, io.EOF) {
				rpcErr = err
			}
		case <-timer.C:
		}
	}
	return errors.Join(rpcErr, httpErr)
}
