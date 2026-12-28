package extmgr

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/rpc"
)

type migrationTargetStore interface {
	ExtensionStorageSpaceID(context.Context, string, time.Time) (string, bool, error)
	ReadMigrationTarget(context.Context, string, string, string, string, time.Time) (db.HealthMigrationTarget, error)
}

// InspectClaimedMigrationTarget verifies official provenance, local (non-remote) execution, exact generation and
// storage space, required record grants and required contributions. The caller supplies the Health contract through
// the generic modapi policy; no Health ID is hardcoded here.
func (h *Manager) InspectClaimedMigrationTarget(ctx context.Context, contract modapi.ClaimedModuleContract) (db.HealthMigrationInstallation, error) {
	out := db.HealthMigrationInstallation{SupportedFormats: []int{1}}
	if h == nil || h.extensions == nil || h.extensions.reg == nil {
		return out, errors.New("extension registry is unavailable")
	}
	p := h.extensions.reg.SnapshotExact(string(contract.ID))
	if p == nil || p.Full == nil {
		return out, fmt.Errorf("claimed module %s is not installed", contract.ID)
	}
	out.Problem = p.Problem
	out.Official = h.installedOfficialPackage(ctx, p.Record)
	out.Signed = out.Official
	out.Remote = p.Record.Remote != nil
	out.ConverterSupported = p.Full.Runtime.SpeaksRPC()

	spaces, ok := h.store.(migrationTargetStore)
	if !ok {
		return out, errors.New("manager database cannot inspect migration target")
	}
	spaceID, found, err := spaces.ExtensionStorageSpaceID(ctx, p.Record.StorageKey(), p.Record.InstalledAt)
	if err != nil || !found {
		return out, fmt.Errorf("active storage space not found: %w", err)
	}
	identity := claimedProviderIdentity(h.opts.ManagerID, p)
	target, err := spaces.ReadMigrationTarget(ctx, p.Record.ID, p.Record.StorageKey(), string(contract.ID),
		string(identity.DeviceInstallationID), p.Record.InstalledAt)
	if err != nil {
		return out, err
	}
	if target.SpaceID != spaceID || target.PackageDigest != p.Record.PackageDigest {
		return out, db.ErrHealthMigrationConflict
	}
	target.PackageVersion = p.Record.Version
	out.Target = target
	out.GrantsComplete = p.Record.GrantedDigest != "" && p.Record.GrantedDigest == extension.Digest(p.Full) &&
		p.Record.Source == extension.SourceInstalled && p.Full.Runtime.SpeaksRPC()
	for _, collection := range contract.RequiredRecords {
		if !p.Record.Granted.Storage.AllowsRecord(extension.RecordCollection(collection)) {
			out.GrantsComplete = false
		}
	}
	out.ContributionsComplete = true
	for _, required := range contract.RequiredContributions {
		point, id, _ := cutMigrationContribution(required)
		if !slices.Contains(p.Full.Items(point), id) {
			out.ContributionsComplete = false
		}
	}
	return out, nil
}

func cutMigrationContribution(value string) (point, id string, found bool) {
	for i := 0; i < len(value); i++ {
		if value[i] == '/' {
			return value[:i], value[i+1:], true
		}
	}
	return value, "", false
}

// offlineMigrationDomain is the neutral response from the plugin-private converter. The Manager never interprets the
// record values here; it validates transport shapes and passes normalized bytes to the seed path.
type offlineMigrationDomain struct {
	Version int
	Counts  map[string]int64
	MaxSeq  int64
	Digest  string
	Ops     []offlineMigrationOp
}

// offlineMigrationOp is one base64-decoded converter operation.
type offlineMigrationOp struct {
	Collection string
	Key        string
	SortKey    []byte
	Value      []byte
	SourceSeq  int64
}

// OfflineMigrationProcess is a dedicated stdio RPC process with no hub token, secrets, grants, network callbacks or
// ordinary contribution registration. Its only accepted method is the private converter call.
type OfflineMigrationProcess struct {
	cmd     *exec.Cmd
	peer    *rpc.Peer
	cancel  context.CancelFunc
	wait    chan error
	token   string
	closeMu sync.Once
}

// StartOfflineMigrationConverter starts the exact official package binary in its isolated conversion argv mode.
// command/dir overrides are for the real-package PostgreSQL test harness; production leaves them empty.
func (h *Manager) StartOfflineMigrationConverter(ctx context.Context, target db.HealthMigrationTarget,
	commandOverride, dirOverride string) (*OfflineMigrationProcess, error) {
	command, dir := commandOverride, dirOverride
	if command == "" {
		p := h.extensions.reg.SnapshotExact(target.Extension)
		if p == nil || p.Full == nil {
			return nil, errors.New("official converter package is unavailable")
		}
		runtimeCommand, ok := p.Full.Runtime.Command.For(runtime.GOOS + "-" + runtime.GOARCH)
		if !ok || len(p.Full.Runtime.Args) != 0 || extension.IsBuiltinCommand(runtimeCommand) {
			return nil, errors.New("official converter executable is unavailable or has incompatible argv")
		}
		command = filepath.Join(p.Dir, filepath.FromSlash(runtimeCommand))
		dir = p.Dir
	}
	return startOfflineMigrationProcess(ctx, command, dir, target.Extension, target.PackageVersion, target.InstallationID)
}

func startOfflineMigrationProcess(ctx context.Context, command, dir, extensionID, version, installationID string) (*OfflineMigrationProcess, error) {
	if command == "" || dir == "" || installationID == "" {
		return nil, errors.New("offline converter requires command, directory and installation identity")
	}
	tokenRaw := make([]byte, 32)
	if _, err := rand.Read(tokenRaw); err != nil {
		return nil, err
	}
	token := hex.EncodeToString(tokenRaw)
	processCtx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(processCtx, command, "--health-legacy-migration")
	cmd.Dir = dir
	// Deliberately do not inherit PERSONA_* or the hub environment. The converter gets no database URL, hub token,
	// secret key or user configuration.
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "TMPDIR=" + os.TempDir(), "LANG=C.UTF-8",
		"HOME=" + dir, "PERSONA_PLUGIN_DIR=" + dir, "PERSONA_PLUGIN_ID=" + extensionID,
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, err
	}
	wait := make(chan error, 1)
	go func() { wait <- cmd.Wait() }()
	peer := rpc.New("hm4", stdin)
	go func() { _ = peer.Serve(processCtx, stdout) }()
	process := &OfflineMigrationProcess{cmd: cmd, peer: peer, cancel: cancel, wait: wait, token: token}
	initCtx, initCancel := context.WithTimeout(ctx, 30*time.Second)
	defer initCancel()
	params := map[string]any{
		"protocol":  extension.Protocol,
		"hub":       map[string]any{},
		"extension": map[string]any{"id": extensionID, "version": version},
		"granted":   map[string]any{},
		"migration_context": map[string]any{
			"token": token, "installation": installationID,
		},
	}
	var result any
	if err := peer.Call(initCtx, "initialize", params, &result); err != nil {
		process.Close()
		return nil, fmt.Errorf("initialize offline converter: %w", err)
	}
	return process, nil
}

// Convert calls exactly health_migration/convert for one frozen domain.
func (p *OfflineMigrationProcess) Convert(ctx context.Context, domain string, rows json.RawMessage) (offlineMigrationDomain, error) {
	if p == nil || p.peer == nil {
		return offlineMigrationDomain{}, errors.New("converter is closed")
	}
	params := struct {
		Version int             `json:"version"`
		Domain  string          `json:"domain"`
		Token   string          `json:"token"`
		Rows    json.RawMessage `json:"rows"`
	}{Version: 1, Domain: domain, Token: p.token, Rows: rows}
	var response struct {
		Version int `json:"version"`
		Summary struct {
			Counts map[string]int64 `json:"counts"`
			MaxSeq int64            `json:"max_seq"`
			Digest string           `json:"digest"`
		} `json:"summary"`
		Ops []struct {
			Collection string `json:"collection"`
			Key        string `json:"key"`
			SortKeyB64 string `json:"sort_key_b64"`
			DataB64    string `json:"data_b64"`
			SourceSeq  int64  `json:"source_seq"`
		} `json:"ops"`
	}
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	if err := p.peer.Call(callCtx, "health_migration.convert", params, &response); err != nil {
		return offlineMigrationDomain{}, err
	}
	out := offlineMigrationDomain{Version: response.Version, Counts: response.Summary.Counts,
		MaxSeq: response.Summary.MaxSeq, Digest: response.Summary.Digest}
	for _, op := range response.Ops {
		sortKey, err := base64.StdEncoding.DecodeString(op.SortKeyB64)
		if err != nil {
			return offlineMigrationDomain{}, fmt.Errorf("invalid converter sort key: %w", err)
		}
		value, err := base64.StdEncoding.DecodeString(op.DataB64)
		if err != nil {
			return offlineMigrationDomain{}, fmt.Errorf("invalid converter value: %w", err)
		}
		out.Ops = append(out.Ops, offlineMigrationOp{Collection: op.Collection, Key: op.Key,
			SortKey: sortKey, Value: value, SourceSeq: op.SourceSeq})
	}
	return out, nil
}

// ConvertMigrationDomain converts a snapshot domain through the isolated converter and returns persistence-layer seed ops.
func (p *OfflineMigrationProcess) ConvertMigrationDomain(ctx context.Context, domain string,
	rows json.RawMessage) (db.HealthMigrationDomainResult, error) {
	result, err := p.Convert(ctx, domain, rows)
	if err != nil {
		return db.HealthMigrationDomainResult{}, err
	}
	ops := make([]db.HealthMigrationSeedOp, 0, len(result.Ops))
	for _, op := range result.Ops {
		ops = append(ops, db.HealthMigrationSeedOp{
			Collection: op.Collection, Key: op.Key, SortKey: op.SortKey,
			Value: op.Value, SourceSeq: op.SourceSeq,
		})
	}
	return db.HealthMigrationDomainResult{
		Version: result.Version, Counts: result.Counts, MaxSeq: result.MaxSeq,
		Digest: result.Digest, Ops: ops,
	}, nil
}

// Close terminates the isolated process and waits for it.
func (p *OfflineMigrationProcess) Close() error {
	if p == nil {
		return nil
	}
	var err error
	p.closeMu.Do(func() {
		p.peer.Close(io.EOF)
		p.cancel()
		select {
		case err = <-p.wait:
		case <-time.After(5 * time.Second):
			_ = p.cmd.Process.Kill()
			err = <-p.wait
		}
	})
	return err
}
