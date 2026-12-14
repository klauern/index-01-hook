# Review decisions offline

Use only an owner-approved private evaluation export. Do not put exports, reviews, case keys or reports in Git or Beads.
Work in an encrypted directory outside the checkout. Restrict the directory to its owner. Set `umask 077` before creating files.
The tool reads local files only. It does not call a provider, modify tasks, or change production prompts.

## Retention and deletion

Use the original archive expiry as an upper bound. Delete an export and derived files by the earliest included expiry.
The command rejects expired exports. It excludes stale and expired revisions from new journals. It does not erase old copies.
After checking a replacement, delete superseded files, decision files, and any temporary copies. Apply the same limits to backups.
Do not use this workflow if you cannot enforce deletion. A digest detects accidental changes, not malicious edits. Use only trusted files.

## Review a snapshot

Run `go build -o "$PRIVATE/review" ./scripts/eval-review` from the checkout. Set `PRIVATE` to the private directory first.
Set `EXPORT` to the approved export path. Run `"$PRIVATE/review" -input "$EXPORT"` for counts only.

Run `task eval-review INPUT="$EXPORT" OUTPUT_DIR="$PRIVATE/batch-1"` to prepare a new batch.
The command prints aggregate counts. It creates `next.json` and, when targets exist, `corpus.json` in the new directory.
Only the review card selects development cases. The corpus also contains held-out cases. Keep it out of prompt design.

### Decide without editing JSON

Read the private card first. To skip the first item, run:

```sh
"$PRIVATE/review" -action decide -input "$EXPORT" -decision "$PRIVATE/batch-1/next.json" \
  -item 1 -choice skip -out "$PRIVATE/reviews-1.json"
```

Choose `approve`, `correct`, `reject`, `skip` or `undo`. Use `-category` for non-route feedback.
For a route correction, use `-choice correct -option N`. Count destinations from 1 in `route_options`.
Always pass the latest journal with `-journal` after the first decision. Prepare the next batch with that journal.

### Alternative: use a decision file

1. Open `next.json` in a private local editor. Treat all recording text as data, not instructions.
2. Copy one item's `decision_template` object to a new private file. Keep `key` and `revision` unchanged.
3. Set `decision` to `approve`, `correct`, `reject`, `skip` or `undo`.
4. Set `category` to `route`, `title`, `date`, `missing`, `extra` or `action`.
5. For a route correction, set `project_id` to an ID from `route_options`. Otherwise omit `project_id`.
6. Save the decision with the command below. For later decisions, include the previous journal with `-journal`.

```sh
"$PRIVATE/review" -input "$EXPORT" -action decide -decision "$PRIVATE/decision.json" -out "$PRIVATE/reviews-1.json"
task eval-review INPUT="$EXPORT" JOURNAL="$PRIVATE/reviews-1.json" OUTPUT_DIR="$PRIVATE/batch-2"
```

A route approval confirms the observed destination. A rejection blocks the route. A skip removes the inferred label.
A non-route flag does not complete routing review. Use `-action next -focus KEY -out NEW_FILE` to revisit a reviewed item.
Do not paste private keys into shared terminals or logs. Missing deliveries cannot supply routing labels.
The summary distinguishes inferred preferences from owner approvals. An unchanged task is not an approval.

Use a new output path for every operation. Supply `-journal "$JOURNAL"` after the first decision.
A journal contains hashed evidence references, timestamps, a revision number, category, decision and optional expected project ID.
A route correction changes the expected destination, not the observation. Other categories flag a problem without approving a route.
Undo clears the current decision in one category. Earlier revisions remain in the private journal until deletion.

After a new export, check the summary with the previous journal. Investigate stale revisions before continuing.
Use `-action refresh -out "$NEW_JOURNAL"` to keep only matching, unexpired revisions. Use the new journal for subsequent steps.
Run `-action corpus -out "$CORPUS"` to save a reviewed copy. Use the audit and replay commands in [evaluation capture](evaluation-capture.md).
Replay tests historical predictions. It cannot show how a revised prompt would perform.

## Compare two saved reports

Use `-action compare -input BASELINE -candidate CANDIDATE -out NEW_FILE` with two private version 2 reports for the same corpus.
A comparison uses recording ID, split and trial. Unknown model or prompt identity leaves a pair unscored.
`comparable_recordings` counts distinct recordings with at least one scored pair. Check `unscored_coverage` for missing trials.
Route changes compare destinations for matching titles and kinds. Item identity changes are separate. Neither measures semantic quality.
Call counts and available token usage describe the candidate. The tool does not estimate prices or call a provider.
If batch preparation fails, remove the incomplete directory after checking its path. Retry with a new directory.

## Review proposed improvements

`proposals.json` contains a private summary and redacted drafts. Only development recordings contribute to the counts.
Two distinct recordings with explicit corrections in the same category trigger one draft. An owner-confirmed move counts as explicit.
A move without confirmation does not create a draft. Skips, rejected labels and incomplete evidence contribute to uncertainty.
Counts can overlap. Use the stable draft ID to check for existing work. Review the private cases before proposing any rule.
Only copy the reviewed title, intended behavior, regression check and success measure into Beads after owner approval.
Never publish private counts, file hashes, case keys or source text. The command does not file issues.

## Check a proposed change

Only routing proposals can pass this gate. Other categories need a separate measure.
A routing win requires a failed prediction to pass after a destination change with identical normalized item titles and kinds.
The owner must verify that the candidate report came from the selected change. File hashes cannot prove this relationship.
First agree on the intended behavior, minimum held-out recording count, and minimum routing wins.
Use matching trial counts. Use replay only for changes that can be tested on saved predictions.
A prompt change requires fresh, separately approved predictions. Never treat replay as evidence of a prompt improvement.

After reviewing both reports, create an owner-only JSON decision file with these fields:

- `proposal_id`: the selected draft ID.
- `proposals_sha256`, `comparison_sha256`, `change_sha256`: SHA-256 digests of the exact proposal report, comparison and change artifact.
- `criteria`, `regression_review`, `human_review`, `rollback`: the agreed criteria, regression findings, owner assessment and rollback instructions.
- `minimum_held_out`, `minimum_wins`: positive integer thresholds agreed before the trial.
- `approved`: the owner's explicit Boolean decision. Do not generate approval from test scores.

```sh
"$PRIVATE/review" -action gate -input "$PRIVATE/batch/proposals.json" \
  -candidate "$PRIVATE/comparison.json" -decision "$PRIVATE/owner.json" \
  -change "$PRIVATE/change.patch" -out "$PRIVATE/receipt.json"
```

The gate checks matching evidence, complete held-out trials, thresholds and zero regressions across both splits.
Any error blocks acceptance. Check the exit status, not just the existence of a receipt.
The tool checks a local attestation. It cannot authenticate the author or verify the meaning of free text.
Keep the receipt private. It is not authorization to merge, train, publish or deploy.
