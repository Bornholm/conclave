# Conclave

Conclave reviews a pull request with several local coding agents at once. Each agent gets its own disposable Git worktree at the pull request head, reads the code and prints a JSON report. A lead agent checks the reports against the code, merges the duplicates and writes one Markdown review with a verdict.

It works with GitHub, with Gitea or Forgejo, and with GitLab. [Claude Code](https://docs.anthropic.com/claude-code), [OpenCode](https://opencode.ai) and [Pi](https://github.com/badlogic/pi-mono) are configured in the example file. Any command that reads a prompt and prints one JSON object can be a reviewer.

## Install

```bash
curl -fsSL https://raw.githubusercontent.com/Bornholm/conclave/refs/heads/master/install.sh | sh
```

The script installs the Debian or Arch package when it can, the bare binary otherwise, and verifies the checksum first. Options and the `go install` alternative are in [docs/install.md](docs/install.md).

## Use

```bash
cd my-repo
conclave config example > .conclave.yaml   # then edit the agents section
conclave config validate
conclave agents install pi                 # optional: pacing extension and skills for Pi
conclave agents install claude             # optional: skills for Claude Code (or opencode, codex)
conclave review 123 > review.md
conclave review 123 --since last > review.md   # after fixes: what was fixed, what remains, what is new
```

Only the review goes to `stdout`. Logs go to `stderr`.

A branch can be reviewed before it has a pull request. Without a number, `conclave review` reviews local commits: the forge is not contacted, the commit messages stand in for the description, and there is no discussion or linked issue to read.

```bash
conclave review                    # HEAD against the default branch
conclave review feat/cache         # a branch against the default branch
conclave review main..feat/cache   # against an explicit base
conclave review HEAD~3..HEAD       # the last three commits only
conclave review --since last       # after fixes, against the last review of the same branch or range
```

The default branch is the one the remote's `HEAD` names, else `main` or `master`. A range is reviewed from the merge base of its two ends, as a pull request would be. Uncommitted changes are not reviewed: Conclave warns when there are some.

When a provider runs out of quota, switch every agent to another one with a [profile](docs/configuration.md#variables-and-profiles) declared in the configuration: `conclave review 123 --profile openrouter`.

Or let Conclave watch the repository. `conclave loop` reviews the open pull requests nobody has reviewed yet, submits the review on the forge in the pull request's language, and runs another round on each push until it approves or the rounds run out. The CI weighs on the verdict: a failed check requests changes, and the loop waits for a running one before reviewing.

```bash
conclave loop --dry-run    # one pass, the comments printed instead of submitted
conclave loop              # a pass every 5 minutes
```

The same agents also triage issues. Each one is labelled from the taxonomy the forge defines, and gets a status that has to be backed by evidence: still present, fixed, obsolete, duplicate or needs information.

```bash
conclave triage 12 13 14 > triage.md
conclave triage --all --since 90d --limit 20
conclave triage --all --apply          # adds the proposed labels, never closes
```

And they plan the work. `conclave plan` reads an issue and the code, has each agent write an implementation plan, and the lead turns them into one: an approach, the alternative it set aside, ordered steps with the files they touch and what proves each one done.

```bash
conclave plan 42 > plan.md
```

They also answer questions. `conclave ask` puts one question to every agent, has the lead turn the answers into one, and publishes the points they disagreed on instead of averaging them. It needs no forge and no ticket, and the question only touches a repository when `--project` says so.

```bash
conclave ask "What does a Go context cancellation actually interrupt?"
conclave ask --project . "Where is the retry policy of the HTTP client?"
kubectl logs deploy/api | conclave ask -q "What is crashing here, and why?" --context -
```

The question comes from an argument, from `--question` or, when neither is given, from standard input. `--context` adds the material it must be answered against, from a file or from standard input with `-`: that is how a log, a diff or a whole document travels with a short question.

## Read more

- [How a run works](docs/how-it-works.md), from the fetch to the artifacts, and what the prompts impose on the agents.
- [Incremental review](docs/incremental-review.md), measuring a review against the previous one, with the author's answers.
- [Loop](docs/loop.md), which pull requests it takes up, when it stops, and how the comment is written.
- [Triage](docs/triage.md), what a status means and what it takes to earn it.
- [Plan](docs/plan.md), why several agents plan and only one plan comes out.
- [Ask](docs/ask.md), how a question is passed, and what happens when the agents disagree.
- [Agents](docs/agents.md), what `conclave agents install` adds to a coding agent: the skills that drive Conclave from a session and, for Pi, the extension that makes a run answer before its timeout.
- [Configuration](docs/configuration.md), the settings people get wrong and the contract an agent must honor.
- [`.conclave.example.yaml`](.conclave.example.yaml), the full reference with the three agents.

## Development

```bash
go vet ./...
go test -race ./...
```

The test suite uses a fake agent and temporary Git repositories. It never calls a real forge or a real model.

## License

MIT, see [LICENSE](./LICENSE).
