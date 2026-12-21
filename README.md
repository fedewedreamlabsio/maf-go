# Minimal Agent Framework for Go

See what an agent did between the prompt and the answer. `maf` records each model turn, tool call and result as a line of JSON. One Go binary can run the agent, print its timeline or replay the recorded result offline.

[Example trace](examples/runs/edition/events.jsonl) · [Runtime loop](internal/runtime/runtime.go) · [Python edition](https://github.com/fedewedreamlabsio/minimal-agent-framework)

## Replay a run in under a minute

Use Go 1.22.2 or newer. The build uses only the Go standard library. The example runs without a provider, API key or network connection once you have the code and Go installed.

```sh
git clone https://github.com/fedewedreamlabsio/maf-go.git
cd maf-go
go build -o bin/maf ./cmd/maf
(cd examples && ../bin/maf trace --run-id edition)
(cd examples && ../bin/maf replay --run-id edition)
```

The example asks the agent to save `field notes` under `edition`, then read it back. A scripted local provider generated the nine events. Compare the two calls in the timeline with the final answer in [the saved state](examples/runs/edition/state.json).

| Event | What to look for |
| --- | --- |
| 03–04 | The agent sets the value. The tool acknowledges the write. |
| 06–07 | The agent asks for the same key. The tool returns the stored text. |
| 09 | The agent answers “The saved edition is field notes.” |

`trace` prints the timeline. `replay` reads the saved events, metadata and state and prints JSON. Neither command calls a model or executes a tool.

## Run with a provider

Set `OPENAI_API_KEY` in your environment. Live runs send input and tool results to the configured provider and can incur charges. The [Responses adapter](internal/adapters/openai/responses.go) uses [response chaining](https://developers.openai.com/api/docs/guides/conversation-state/) for [tool calls](https://developers.openai.com/api/docs/guides/function-calling/). A custom endpoint must support `previous_response_id`.

```sh
./bin/maf run --input "Save field notes under edition, then read the value back." \
  --tools kv --max-steps 5 --max-tokens 1500 --timeout 45s
```

Copy the printed run ID into `./bin/maf trace --run-id <id>` or `./bin/maf replay --run-id <id>` from the same directory. Add `--stream` to print lifecycle events as the run progresses.

Set `OPENAI_MODEL` or `OPENAI_BASE_URL` to change the defaults. The `--model` and `--base-url` flags take precedence. Optional `OPENAI_ORG_ID` and `OPENAI_PROJECT_ID` select the provider organization and project.

## Decide what the agent can access

**Only `kv` is enabled by default.** It stores strings in memory for the duration of a run. Use `--tools` with a comma-separated list to replace the default. For example, `--tools kv,fs.read` also permits file reads.

| Tool | Access |
| --- | --- |
| `fs.read`, `fs.list`, `fs.write` | Read, list or write paths with the process's permissions. |
| `shell.exec` | Start local commands with the process's permissions. |
| `http.fetch` | Make requests to the [configured local endpoints](internal/cli/run.go). |

There is no sandbox. Use an isolated environment for tools with host access. Local files in `runs/<id>/` can contain prompts, paths, arguments and results. Review them before sharing. The [sample](examples/runs/edition) uses synthetic data.

## Develop

```sh
go vet ./...
go test -p 2 ./...
```

The tests use local fixtures. Linux on AMD64 also runs the [packaged binary tests](internal/cli/binary_packaging_test.go) in fresh directories.

[MIT license](LICENSE)
