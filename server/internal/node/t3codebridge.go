package node

import (
	"context"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/t3code"
	visit "github.com/nwverse/persona/server/internal/node/agentexec/t3code/visit"
	"github.com/nwverse/persona/server/internal/proto"
)

// Thin RuntimeHost wiring for the in-process T3 Code bridge. The bridge protocol
// and adapter logic live in server/internal/node/agentexec/t3code; this file owns the
// RuntimeHost lifecycle state and the Node engine probe.

const t3codeRuntimeID = t3code.RuntimeID

// t3codeBin resolves the local t3 binary for the engine probe; TestMain and engine
// probe tests override it to isolate host PATH lookups.
var t3codeBin = t3code.Bin

// t3codeBridgeState is the RuntimeHost-owned lifecycle wrapper for the T3 Code bridge.
type t3codeBridgeState struct {
	lifecycleMu sync.Mutex
	mu          sync.Mutex
	cancel      context.CancelFunc
	done        chan struct{}
	status      string
}

func (rh *RuntimeHost) setT3CodeBridge(on bool) {
	if !on {
		rh.stopT3CodeBridge("the engine is not T3 Code any more")
		return
	}
	b := rh.t3code()
	b.lifecycleMu.Lock()
	defer b.lifecycleMu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cancel != nil {
		return
	}
	ctx, cancel := rh.bridgeContext()
	done := make(chan struct{})
	b.cancel, b.done, b.status = cancel, done, ""
	go rh.t3codeBridgeLoop(ctx, done)
}

func (rh *RuntimeHost) stopT3CodeBridge(reason string) {
	b := rh.t3code()
	rh.stopEngineBridge("t3code", &b.lifecycleMu, &b.mu, &b.cancel, &b.done, reason)
}

func (rh *RuntimeHost) t3codeBridgeStatus() string {
	rh.t3code().mu.Lock()
	defer rh.t3code().mu.Unlock()
	if rh.t3code().cancel == nil {
		return ""
	}
	return rh.t3code().status
}

func (rh *RuntimeHost) setT3CodeStatus(s string) {
	rh.t3code().mu.Lock()
	rh.t3code().status = s
	rh.t3code().mu.Unlock()
}

func (rh *RuntimeHost) t3codeBridgeLoop(ctx context.Context, done chan struct{}) {
	defer close(done)
	for ctx.Err() == nil {
		if st, ok := t3code.ServerOf(t3code.Home()); ok {
			err := rh.runT3CodeBridge(ctx, st)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				rh.setT3CodeStatus(err.Error())
				rh.logger.Printf("t3code bridge: %v (again in %s)", err, t3code.RestartInterval)
			}
		} else {
			rh.setT3CodeStatus("")
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(t3code.RestartInterval):
		}
	}
}

func (rh *RuntimeHost) runT3CodeBridge(ctx context.Context, st t3code.ServerState) error {
	// If an external runtime connection already owns "t3code", yield until it leaves.
	if rh.reg != nil {
		rh.reg.mu.Lock()
		existing := rh.reg.byRuntime(t3codeRuntimeID)
		rh.reg.mu.Unlock()
		if existing != nil {
			return nil
		}
	}
	sid, token, err := issueT3CodeSession(ctx)
	if err != nil {
		return err
	}
	// Revoked however the bridge ends, on a context of its own (ctx may be over already), as is the session the bridge
	// tells T3 Code what was seen in Persona with.
	defer visit.Revoke(t3code.Run, sid, rh.logger.Printf)
	visitor := visit.New(st.MCPEndpoint(), t3code.Run, rh.logger.Printf)
	defer visitor.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	hostEnd, bridgeEnd := net.Pipe()
	go func() {
		rh.serveConn(ctx, hostEnd, "")
		cancel()
	}()
	b := t3code.NewBridge(t3code.NewMCP(st.MCPEndpoint(), token), bridgeEnd, rh.logger.Printf,
		visitor, st.Settings(), st.StateDB(), rh.dataDir)
	rh.setT3CodeStatus("")
	ver := firstOf(st.ServerVersion, rh.version)
	return b.Run(ctx, ver)
}

// issueT3CodeSession issues the bridge's MCP client session.
func issueT3CodeSession(ctx context.Context) (id, token string, err error) {
	id, token, err = visit.Issue(ctx, t3code.Run, "mcp-client", "Persona", t3code.SessionTTL)
	if errors.Is(err, visit.ErrNoSession) {
		err = errors.New("t3 auth session issue 没有给出会话")
	}
	return id, token, err
}

// t3codeEngine is T3 Code as found on this machine.
func (n *Node) t3codeEngine(ctx context.Context) proto.Engine {
	e := proto.Engine{ID: proto.EngineT3Code, Name: proto.EngineNames[proto.EngineT3Code]}
	if n.runtimes != nil {
		n.runtimes.mu.Lock()
		h := n.runtimes.byRuntime(t3codeRuntimeID)
		n.runtimes.mu.Unlock()
		if h != nil {
			h.mu.Lock()
			e.Version = h.hello.Version
			h.mu.Unlock()
			e.Available = true
			return e
		}
	}
	st, running := t3code.ServerOf(t3code.Home())
	bin := t3codeBin()
	e.Available = running || bin != ""
	if running {
		e.Version = st.ServerVersion
		switch {
		case bin == "":
			e.Note = "T3 Code 在运行，但这台电脑上找不到 t3 命令行"
		case n.runtimeHost != nil:
			if s := n.runtimeHost.t3codeBridgeStatus(); s != "" {
				e.Note = "T3 Code 在运行，但 Persona 连不上它：" + s
			}
		}
	}
	return e
}

// t3codeHome / t3codeServerOf are node-root wrappers used by the transcript and usage adapters.
func t3codeHome() string { return t3code.Home() }

func t3codeServerOf(home string) (t3code.ServerState, bool) {
	return t3code.ServerOf(home)
}
