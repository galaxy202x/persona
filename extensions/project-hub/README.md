# Project Hub (`project-hub`)

Project coordination, causal evolution topology, outcome review, and controlled knowledge-base write-back extension for Persona.

See the [User Guide](../../docs/extensions/project-hub.md) for capabilities, the 14-scope Hub permission model, the 5-tool local `project-hub mcp` server, configuration options, and setup instructions. See [Extensions README](../README.md) for repository-wide extension rules.

## Local development and verification

```sh
# Format, vet, and run race-enabled Go unit tests
go -C extensions/project-hub vet ./...
go -C extensions/project-hub test -race -count=1 ./...

# Validate manifests, layout, isolation, hub tools, catalog l10n, and version handshake
python3 -I scripts/extensions/check-layout.py
python3 -I scripts/extensions/check-isolation.py
python3 -I scripts/extensions/manifest.py check
python3 -I scripts/extensions/hub_tools.py check
python3 -I scripts/extensions/catalog_l10n.py check
python3 -I scripts/extensions/check-program-version.py project-hub

# Package all 4 platforms (linux-amd64, linux-arm64, darwin-arm64, darwin-amd64)
bash scripts/extensions/package.sh project-hub
```

To run the offline Chromium UI regression suite locally (requires `playwright-core` and a local Chromium binary):

```sh
NODE_PATH=/path/to/node_modules node extensions/project-hub/scripts/board_test.cjs
```
