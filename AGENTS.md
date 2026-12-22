# AGENTS.md

Guidance for agent sessions in this repository, including Codex or Claude sessions the operator runs directly (not spawned by panewire).

## Opening a PR from an operator-run session

mergewake reviews and merges a PR only when it carries a task trailer block. Without it the review is blocked (`missing-task-trailer`) and the PR waits.

1. Create or reuse an hk task whose title ends with the grade and tier, for example:

       handoffkeep tasks add --project factortrail --lane auto_trader-design \
         --title "board movers: show fresh Fillwire trades (grade B, T2)" --priority 2 --expected 2h

2. Append the trailer block to the **end** of the PR body, and keep it there whenever you edit the body:

       ~/work/rstack/bin/pr-trailers --task <id> --family codex --profile codex --lane auto_trader-design

   `--family` and `--profile` name the agent that wrote the change. The values above are for a Codex session; a Claude session passes its own.

   It prints `Mergewake-Task`, `Mergewake-Grade`, `Mergewake-Tier`, `Mergewake-Author-Family`, `Mergewake-Author-Profile` and `Mergewake-Notify-Lane`. Rewriting the body without this block blocks the review again.

3. Answer review findings on the PR as its author (fix, or reply with a reason). Findings are routed to `auto_trader-design`, which does not take over an operator's branch unless asked.

## Merging

The operator may merge their own PR directly on GitHub at any time. mergewake still watches `main` after the merge and opens a revert if CI turns red. Deploys stay with the design session (the paths that need approval are under `deploy_approval` in `.mergewake/policy.yaml`; `docs/service.md` describes the promotion flow).
