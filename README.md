# Stet

An editorial team of AI agents that won't let a post through until its sources hold up.

*Stet* is the mark a proofreader writes to say "let it stand". Here it means the same: the editor approves one exact text, and changing a single character voids the approval.

Give Stet a technical topic and it returns a LinkedIn draft with its sources and an editorial decision. It never publishes anything.

## How it works

```mermaid
flowchart LR
  T[Topic] --> R[Researcher]
  R -->|report with sources| W[Writer]
  W -->|draft| E[Editor]
  E -->|revision required| W
  E -->|research required| R
  E -->|approved| H[You confirm]
```

- **Separate sessions.** Every step opens a new Claude Code session, so the editor never shares context with the writer.
- **Least privilege.** Only the researcher can use web search and fetch. The writer and editor have no tools. Stet checks the tools each session reports and cancels it if something else appears.
- **Approval tied to the text.** An approval records the SHA-256 of the draft. If the file changes, it goes back to the editor.
- **Limits.** By default a run gets three reviews and two research sessions, then stops and tells you what is still open.
- **A person decides.** Stet lists the personal opinions and experiences in the draft for you to check, and keeps the post as pending until you confirm it.

The engine is written in Go with the standard library only. The workflow, prompts and JSON contracts live in [`definition/`](definition) and are embedded in the binary.

## Requirements

One of these, signed in with your subscription. Runs use its quota, and API keys are not supported.

- Claude Code 2.1.354 or later in the 2.1 series, with a personal Pro, Max or Ultra plan. Managed Claude Code configurations are not supported.
- Codex 0.170 or later in the 0.x series, with a ChatGPT plan. See [Run it with Codex](#run-it-with-codex).
To build from source you also need Go 1.22 or later.

You can call Stet from several agents. Whichever you call it from, **Claude Code does the editorial work unless you pass `--runtime codex`**.

## Install

1. Install the command:

   ```text
   go install github.com/hhcarmenate/stet/cmd/stet@latest
   ```

   Or download a binary from [Releases](https://github.com/hhcarmenate/stet/releases), rename it to `stet` (`stet.exe` on Windows) and put it on your `PATH`. Check it with `stet --version`.

2. Add the skill to your agent:

   | Agent | Install | Use |
   | --- | --- | --- |
   | Claude Code | `claude plugin marketplace add hhcarmenate/stet`<br>`claude plugin install stet@stet` | `/stet:stet <topic>` |
   | Codex | `codex plugin marketplace add hhcarmenate/stet`<br>`codex plugin add stet@stet` | `$stet <topic>` |
   | OpenCode and other agents that read `~/.agents/skills` | Copy [`skills/stet`](skills/stet) to `~/.agents/skills/stet` | Ask for a post about your topic |

   In Claude Code, copy [`skills/stet`](skills/stet) to `~/.claude/skills/stet` instead of installing the plugin if you prefer the shorter `/stet <topic>`.

## Use it from the terminal

```text
stet -- "AI-assisted software development"
stet --author "Ada Lovelace, a backend developer" --language Spanish -- "Database migrations"
stet --runtime mock -- "Offline demonstration with synthetic data"
stet --deliver <run-directory>
stet --confirm <run-directory> --draft-sha256 <hash>
stet --resume <run-directory> --authorize-resume --additional-reviews 2 --instructions "Narrow the example."
```

A run usually takes 2 to 11 minutes. `stet --help` lists every option.

| Variable | Purpose |
| --- | --- |
| `STET_AUTHOR` | Default byline, so you don't have to pass `--author` |
| `STET_HOME` | Where runs are stored, in a `runs` folder (default `~/.stet`) |

Each run keeps its reports, drafts, reviews, decisions and session traces in its own directory. Those files contain your topics and drafts.

## Statuses

| Status | Meaning |
| --- | --- |
| `APPROVED` | The editor accepted the draft. Your confirmation is still pending |
| `REJECTED` | The editor found no angle worth publishing |
| `REVIEW_LIMIT_REACHED`, `RESEARCH_LIMIT_REACHED` | The budget ran out. You can continue with `--resume` |
| `APPROVAL_INVALIDATED` | The draft changed after approval |
| `FAILED` | Something broke. The exit code is not zero and the files are kept |

## What it can't promise

Stet checks that the researcher really used the web tools, and an independent editor compares the draft with the research report. The editor works offline and does not open the sources again, so a wrong source can still get through. Read the draft and its sources before you post.

## Run it with Codex

```text
stet --runtime codex -- "AI-assisted software development"
```

Use the same `--runtime` when you deliver or resume that run. The workflow, the prompts and the approval are the same, but the isolation is weaker:

- Claude Code reports the tools of each session before it starts, and Stet checks that list. Codex doesn't report one. Stet turns off the shell, apps, plugins, subagents and web search where a role must not have it, but a few tools can't be removed, such as the one that edits files.
- Every session runs in Codex's read-only sandbox, in an empty directory. Stet cancels it if the event log shows anything other than an allowed web search.
- Codex adds your personal `AGENTS.md` to every session, so Stet refuses to run when there is one. To keep it, point `CODEX_HOME` to another directory, run `codex login` there and call Stet with that variable set.

## Development

```text
go test ./...
go vet ./...
```

To add another runtime, implement `engine.Runtime` in [`internal/engine/runtime.go`](internal/engine/runtime.go) and register it in `cmd/stet`. A runtime has to enforce each role's tool permissions and start a new session every time.

## License

[MIT](LICENSE)
