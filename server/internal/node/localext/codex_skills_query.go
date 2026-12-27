package localext

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
)

// QueryCodexSkills asks a just-started codex app-server for its skills over its standard streams, without opening a
// thread or running a model. The caller owns the process.
func QueryCodexSkills(stdin io.Writer, stdout io.Reader, cwd string, params map[string]any, out *CodexSkillList) error {
	reader := bufio.NewScanner(stdout)
	reader.Buffer(make([]byte, 4096), 4<<20)
	encoder := json.NewEncoder(stdin)
	call := func(id int, method string, params any, target any) error {
		if err := encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
			return err
		}
		for reader.Scan() {
			var reply struct {
				ID     int             `json:"id"`
				Result json.RawMessage `json:"result"`
				Error  json.RawMessage `json:"error"`
			}
			if json.Unmarshal(reader.Bytes(), &reply) != nil || reply.ID != id {
				continue
			}
			if len(reply.Error) != 0 && string(reply.Error) != "null" {
				return errors.New("runtime could not provide the skill catalog")
			}
			if target != nil {
				return json.Unmarshal(reply.Result, target)
			}
			return nil
		}
		return errors.New("runtime skill catalog connection ended")
	}
	if err := call(1, "initialize", map[string]any{"clientInfo": map[string]string{"name": "persona", "version": "1"},
		"capabilities": map[string]any{"experimentalApi": true}}, nil); err != nil {
		return err
	}
	if err := encoder.Encode(map[string]any{"jsonrpc": "2.0", "method": "initialized"}); err != nil {
		return err
	}
	if cwd != "" {
		root := filepath.Join(cwd, ".claude", "skills")
		if st, err := os.Stat(root); err == nil && st.IsDir() {
			// Match codexConn.start: Persona supplies the assistant's installed connector/built-in skills here.
			if err := call(2, "skills/extraRoots/set", map[string]any{"extraRoots": []string{root}}, nil); err != nil {
				return err
			}
		}
	}
	return call(3, "skills/list", params, out)
}
