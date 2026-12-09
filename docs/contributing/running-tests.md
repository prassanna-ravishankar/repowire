# Running Tests

## Quality gates

```bash
cd daemon-go
gofmt -w .
go vet ./...
go test -race ./...
cd ../web
npm test -- --run
npm run build
cd ../daemon-go/cli/assets/channel   # the experimental channel client
bun install --frozen-lockfile
bun test
cd ../../..                          # the OpenCode and Pi plugins, as setup bakes them
REPOWIRE_BAKED_PLUGINS_DIR="$PWD/cli/assets/plugin-types/baked" go test ./cli -run TestWriteBakedPluginsForTheTypeCheck
cd cli/assets/plugin-types && bun install --frozen-lockfile && bunx tsc -p .
```

CI runs the same core gates, typechecks the channel's shipped sources (`server.ts`, `daemon-session.ts`), and strictly typechecks the OpenCode and Pi plugins with their tool manifest baked in, against `@opencode-ai/plugin`, `@earendil-works/pi-coding-agent` and Node's types (`cli/assets/plugin-types`). When either runtime's package moves, bump its pin there and fix what the check reports.

## Notes

- Route and WebSocket tests use `httptest` plus the native WebSocket client.
- SQLite fixtures must stop request/worker producers and release rows, transactions, and borrowed connections before `Store.Close`, then remove their temporary directory. `Store.Close` joins physical SQLite connection opens and closes, including replacement opens whose requesting query was already cancelled; concurrent callers receive the same completed shutdown result. Raw read-only pools have a single close owner. Test this ordering with barriers rather than cleanup retries or sleeps. A hub fixture that sets the hub's store registers `t.Cleanup(h.CloseBackground)` after building the hub, so the hub's replay workers and receipt waits are cancelled and joined before the store's own cleanup (#1099). The lifecycle regression demonstrates a pool shutdown race; it does not establish the natural cause of every #839 CI failure.
- Keep environment-sensitive runtime detection tests hermetic.
- Rebuild and re-run setup after hook changes because hooks run from the recorded binary.
- A test that needs a fresh state database opens it with `internal/statetest.NewStore(t, path)`: a copy of a store migrated once per test binary, since migrating each one costs ~85ms under `-race`. Open with `state.NewStore` only when the test is about what an older or seeded database migrates to.
- Fake peers answer as real ones do. The hub's test client acks `ask` and `notify` frames `accepted`, as the ws-hook does; a client that stays silent makes every send wait out the 750ms ack window. A test that acks by hand sets the client's `ack` to return `""`.
- A test that needs tmux gets its own server from `internal/tmuxtest`, never by calling `tmux` itself. Tests run inside tmux panes, and a bare `tmux` (including a cleanup's `kill-server`) reaches the server named in `$TMUX`: the live one running your agents. `tmuxtest.New` names a private socket with `-S`, puts a shim first on `PATH` so the code under test reaches only that socket, refuses a socket that is the live server's, and stops the server only while its socket exists. `tmuxtest.FollowEnv()` is for code whose subject is how tmux reads `$TMUX` (hooks): the environment then points at the sandbox instead of a shim. On a host that cannot run a tmux server (an agent sandbox that denies the socket or a pane's terminal), these tests skip with tmux's diagnostic instead of failing. Every package whose tests reach code that runs tmux (`main`, `cli`, `codexbridge`, `hooks`, `hub`, `mcpstdio`, `relayserver`, `service`) also has a `TestMain` calling `tmuxtest.Main`: it clears `TMUX` and points `TMUX_TMPDIR` at an empty private directory for the whole test binary, so even an indirect `tmux` call finds no server rather than the live one. A new package that reaches tmux needs the same `TestMain`; `tmuxtest.New` fails a test in a package without it. When the run ends, `TMUX` is pointed at a dead socket before the private directory is removed, so a goroutine still running fails rather than falling back to the live default socket.

For a live test against a throwaway daemon, `source scripts/live-sandbox.sh [dir] [port]` first. It unsets `TMUX` and `TMUX_PANE` (a daemon started with them probes, and could act on, the live tmux server), gives the sandbox its own tmux socket, HOME, port and random token (the port also as `REPOWIRE_DAEMON__PORT`, so a command that reads the address from config, such as `status --check`, never reaches the live daemon), and defines `sb_serve`, `sb_repowire` (always with the sandbox HOME, so not even `--help` prints the real token) and `sb_tmux` (always `-S`). Set `SB_BIN` to the binary under test.

## Related

- [Development setup](development-setup.md)
- [Pre-PR hygiene](pre-pr-hygiene.md)
