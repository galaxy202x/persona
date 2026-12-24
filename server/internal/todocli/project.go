package todocli

// personad todo project: the owner's admin commands for project-scoped integration to-dos. Each command is one admin
// route on the manager, sent with the owner's full credential through the hub; the body is a JSON file (or stdin).
// Nothing is decided here: the manager's store transaction is the command. The catch-up lock window has no command.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/clitext"
	"github.com/nwverse/persona/server/internal/hubclient"
	"github.com/nwverse/persona/server/internal/i18n"
)

const projectUsage = `usage: personad todo project <command> [--scope ID] [--arg VALUE] [--body FILE|-] [--manager ID] [--hub URL] [--token-file PATH]
  scope-create            --body {"project","namespace"}
  scope                   --scope ID
  credential-issue        --scope ID --body {"role":"writer"|"reader"}   (prints the token once)
  credential-revoke       --scope ID --arg CREDENTIAL_ID
  freeze                  --scope ID --body {"freeze":{f_sha,entries,A,X,O},"s_sha"}
  adopt                   --scope ID --body {"key","title","f_sha","s_sha"}
  adopt-evidence          --scope ID
  verify                  --scope ID --body {"ledger":{n:{ledger_entry_sha256,title,status}},"seal":{identity_tail,locator_tail,evidence_list_sha,floor}}
  verify-approve          --scope ID --arg SEQ --body {"report_sha"}
  enable                  --scope ID --body {"ledger","f_sha","seal"}
  open-delivery           --scope ID --body {"entry_evidence_sha"}
  stop                    --scope ID [--body {"evidence_sha"}]
  mark-stopped            --scope ID --body {"handover_evidence_sha"}
  finalize-register       --scope ID --body {"round","attempt","attempt_id","digest","prev_sha256"}
  finalize-check          --scope ID --body (same as finalize-register)
  handover-export         --scope ID --body {"kind":"E1"|"E2"}   (four classes; records its facts digest)
  approval-register       --scope ID --body {"k","r","finalize_digest","e2_digest","facts_digest","prev_approval_digest","plan_digest"}  (e2_digest/facts_digest: a recorded E2 export's)
  approval-status         --scope ID --arg APPROVAL_DIGEST
  owner-acquire           --scope ID --body {"owner_id"}
  release                 --scope ID --body {"owner_id","owner_epoch","release_intent_sha","approval_digest","round","finalize_digest","host_checks_sha"}
  release-verify          --scope ID --body {"n","release_intent_sha","verifier"}
  integrity               --scope ID
  decide                  --scope ID --body {"item","decision":"done_by_hand"|"no_action"|"other","note"}
  export                  --scope ID
  catchup-window open     --scope ID --body {"owner_id","owner_epoch","mode":"write"|"closure","approval_digest","plan_digest","item"}
  catchup-window resume   --scope ID --body {"claim_id","owner_id","owner_epoch"}
  catchup-window close    --scope ID --body {"claim_id","owner_id","owner_epoch","close_reason"}
  catchup-window status   --scope ID [--arg CLAIM_ID]
  (catchup-window only: a refusal prints {"http_status",...,"error":{"code","layer","retryable","detail"}} on stdout, exit 1)
`

type projectCommand struct {
	method, path string // path after /api/v1/project-todos-admin/scopes; {scope} and {arg} are filled in
	body, arg    bool   // takes a body / an --arg
	bodyOptional bool
	argPath      string // with an optional --arg: the path it takes instead
}

// projectCommands map one-to-one onto assistantwire.ProjectTodoAdminRoutes.
var projectCommands = map[string]projectCommand{
	"scope-create":      {method: http.MethodPost, path: "", body: true},
	"scope":             {method: http.MethodGet, path: "/{scope}"},
	"credential-issue":  {method: http.MethodPost, path: "/{scope}/credentials", body: true},
	"credential-revoke": {method: http.MethodPost, path: "/{scope}/credentials/{arg}/revoke", arg: true, body: true, bodyOptional: true},
	"freeze":            {method: http.MethodPost, path: "/{scope}/freeze", body: true},
	"adopt":             {method: http.MethodPost, path: "/{scope}/adopt", body: true},
	"adopt-evidence":    {method: http.MethodGet, path: "/{scope}/adopt-evidence"},
	"verify":            {method: http.MethodPost, path: "/{scope}/verify", body: true},
	"verify-approve":    {method: http.MethodPost, path: "/{scope}/verify/{arg}/approve", arg: true, body: true},
	"enable":            {method: http.MethodPost, path: "/{scope}/enable", body: true},
	"open-delivery":     {method: http.MethodPost, path: "/{scope}/open-delivery", body: true},
	"stop":              {method: http.MethodPost, path: "/{scope}/stop", body: true, bodyOptional: true},
	"mark-stopped":      {method: http.MethodPost, path: "/{scope}/mark-stopped", body: true},
	"finalize-register": {method: http.MethodPost, path: "/{scope}/finalizations", body: true},
	"finalize-check":    {method: http.MethodPost, path: "/{scope}/finalizations/check", body: true},
	"handover-export":   {method: http.MethodPost, path: "/{scope}/handover-export", body: true},
	"approval-register": {method: http.MethodPost, path: "/{scope}/approvals", body: true},
	"approval-status":   {method: http.MethodGet, path: "/{scope}/approvals/{arg}", arg: true},
	"owner-acquire":     {method: http.MethodPost, path: "/{scope}/owner", body: true},
	"release":           {method: http.MethodPost, path: "/{scope}/release", body: true},
	"release-verify":    {method: http.MethodPost, path: "/{scope}/release-verify", body: true},
	"integrity":         {method: http.MethodGet, path: "/{scope}/integrity"},
	"decide":            {method: http.MethodPost, path: "/{scope}/integrity/decide", body: true},
	"export":            {method: http.MethodGet, path: "/{scope}/export"},
	// the catch-up tool's durable claim
	"catchup-window open":   {method: http.MethodPost, path: "/{scope}/catchup-window/open", body: true},
	"catchup-window resume": {method: http.MethodPost, path: "/{scope}/catchup-window/resume", body: true},
	"catchup-window close":  {method: http.MethodPost, path: "/{scope}/catchup-window/close", body: true},
	"catchup-window status": {method: http.MethodGet, path: "/{scope}/catchup-window", argPath: "/{scope}/catchup-window/{arg}"},
}

const projectAdminBase = "/api/v1/project-todos-admin/scopes"

// projectRequest turns the command line into one request: method, path and body; no I/O but reading the body.
func projectRequest(args []string, in io.Reader) (cmd string, method, path string, body []byte, o options, manager string, err error) {
	if len(args) == 0 {
		return "", "", "", nil, o, "", errArguments
	}
	cmd = args[0]
	if cmd == "catchup-window" && len(args) > 1 {
		cmd, args = cmd+" "+args[1], args[1:]
	}
	c, ok := projectCommands[cmd]
	if !ok {
		return "", "", "", nil, o, "", errArguments
	}
	f := flag.NewFlagSet("project "+cmd, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	var scope, arg, bodyPath string
	f.StringVar(&scope, "scope", "", "")
	f.StringVar(&arg, "arg", "", "")
	f.StringVar(&bodyPath, "body", "", "")
	f.StringVar(&manager, "manager", "", "")
	f.StringVar(&o.hub, "hub", "", "")
	f.StringVar(&o.tokenFile, "token-file", "", "")
	if err := f.Parse(args[1:]); err != nil || f.NArg() != 0 {
		return "", "", "", nil, o, "", errArguments
	}
	if c.argPath != "" && arg != "" {
		c.path, c.arg = c.argPath, true
	}
	if strings.Contains(c.path, "{scope}") && !projectID(scope) || c.arg && !projectID(arg) || !c.arg && arg != "" {
		return "", "", "", nil, o, "", errArguments
	}
	path = projectAdminBase + strings.NewReplacer("{scope}", scope, "{arg}", arg).Replace(c.path)
	switch {
	case c.body && bodyPath != "":
		var r io.Reader = in
		if bodyPath != "-" {
			file, err := os.Open(bodyPath)
			if err != nil {
				return "", "", "", nil, o, "", err
			}
			defer file.Close()
			r = file
		}
		body, err = io.ReadAll(io.LimitReader(r, 8<<20+1))
		if err != nil || len(body) > 8<<20 || !json.Valid(body) {
			return "", "", "", nil, o, "", errArguments
		}
	case c.body && c.bodyOptional:
		body = []byte("{}")
	case c.body:
		return "", "", "", nil, o, "", errArguments
	case bodyPath != "":
		return "", "", "", nil, o, "", errArguments
	}
	return cmd, c.method, path, body, o, manager, nil
}

// projectID is a scope, credential, sequence or digest argument: lowercase letters, digits and _ only.
func projectID(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
			return false
		}
	}
	return true
}

func runProject(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	lang := i18n.Terminal()
	help := clitext.Named(projectUsage)
	if len(args) == 0 || len(args) == 1 && (clitext.IsHelpArg(args[0]) || args[0] == "help") {
		_, err := fmt.Fprint(out, help)
		return err
	}
	cmd, method, path, body, o, manager, err := projectRequest(args, in)
	if err != nil {
		if errors.Is(err, errArguments) {
			return clitext.UsageError(help)
		}
		return err
	}
	base, token, err := resolveHubConfig(o.hub, o.tokenFile, lang, help)
	if err != nil {
		return err
	}
	client := hubclient.New(base, token, lang, 60*time.Second)
	if manager != "" {
		client = client.WithManager(manager)
	}
	var reply json.RawMessage
	if body == nil {
		_, err = client.JSON(ctx, method, path, nil, 16<<20, &reply)
	} else {
		err = client.WriteJSON(ctx, method, path, nil, body, 16<<20, &reply)
	}
	if he := (*hubclient.HTTPError)(nil); err != nil && strings.HasPrefix(cmd, "catchup-window ") && errors.As(err, &he) {
		return catchupRefusal(out, he, token)
	}
	if err != nil {
		if token != "" && strings.Contains(err.Error(), token) {
			return errors.New(strings.ReplaceAll(err.Error(), token, "[redacted]"))
		}
		return err
	}
	_, err = fmt.Fprintln(out, string(reply))
	return err
}

// catchupRefusal prints a catchup-window refusal as JSON on stdout, the code machine-readable: {"http_status",
// "error":{"code","layer","retryable","detail"}}. The manager's body is untrusted: code and layer must be identifiers,
// detail keeps only the contract's scalar fields (claim_id, status, generation), and nothing carrying the caller's
// token or a ptc_ credential is copied. Anything else is code "unrecognized" with no other field (the tool stops). The
// command still fails.
func catchupRefusal(out io.Writer, he *hubclient.HTTPError, token string) error {
	type refusal struct {
		Code      string         `json:"code"`
		Layer     string         `json:"layer"`
		Retryable bool           `json:"retryable"`
		Detail    map[string]any `json:"detail,omitempty"`
	}
	safe := func(s string) bool {
		return projectID(s) && len(s) <= 64 && !strings.Contains(s, "ptc_") && (token == "" || !strings.Contains(s, token))
	}
	var b struct {
		Error *refusal `json:"error"`
	}
	r := refusal{Code: "unrecognized"}
	if json.Unmarshal(he.Body, &b) == nil && b.Error != nil && safe(b.Error.Code) && (b.Error.Layer == "" || safe(b.Error.Layer)) {
		r = refusal{Code: b.Error.Code, Layer: b.Error.Layer, Retryable: b.Error.Retryable, Detail: map[string]any{}}
		for k, v := range b.Error.Detail {
			s, isStr := v.(string)
			n, isNum := v.(float64)
			switch {
			case k == "claim_id" && isStr && safe(s) && catchupClaimID(s), k == "status" && isStr && safe(s):
				r.Detail[k] = s
			case k == "generation" && isNum && n >= 0 && n <= 1<<53 && n == float64(int64(n)):
				r.Detail[k] = int64(n)
			}
		}
	}
	raw, _ := json.Marshal(map[string]any{"http_status": he.Status, "error": r})
	if strings.Contains(string(raw), "ptc_") || token != "" && strings.Contains(string(raw), token) {
		r = refusal{Code: "unrecognized"} // last guard: never print a credential
		raw, _ = json.Marshal(map[string]any{"http_status": he.Status, "error": r})
	}
	if _, err := fmt.Fprintln(out, string(raw)); err != nil {
		return err
	}
	return errors.New("catchup-window refused: " + r.Code)
}

// catchupClaimID is a claim id's shape: "ptq_" and 16 to 64 lowercase hex digits.
func catchupClaimID(s string) bool {
	h, ok := strings.CutPrefix(s, "ptq_")
	if !ok || len(h) < 16 || len(h) > 64 {
		return false
	}
	return strings.Trim(h, "0123456789abcdef") == ""
}
