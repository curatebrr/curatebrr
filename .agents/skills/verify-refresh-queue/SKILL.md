---
name: verify-refresh-queue
description: Model-check curatebrr's targeted-refresh queue (refresh_pending, refresh_held, and the dispatch scheduler and workers that drain them) with TLC, to prove a change cannot drop a refresh a media server still owes or start the same folder dispatch twice. Use when a change touches internal/dispatch/dispatch.go, runner.go or manual.go, internal/store/refresh.go or held.go, RecordRetrySent, AdvanceConfirmation, the confirmation pass, the connection fences (currentConnection in internal/store/health.go, and when internal/store/connections.go rotates a connection's revision or credential_revision), or any SQL that writes refresh_pending or refresh_held, and before trusting a refactor of the dispatcher.
---

# Verify the refresh queue

When Radarr, Sonarr or Lidarr reports an import, rename or delete, curatebrr queues the containing folder in `refresh_pending`, waits for the quiet period, and sends one targeted refresh to each Silo or Plex server whose selected libraries cover it. Jellyfin and Emby use the same folder schedule for changed video files in `refresh_files`. An unreachable server's refresh moves to `refresh_held` and is sent when the server comes back. Many goroutines, a restart, and new activity can interleave with any of this. Unit tests cover the orders someone thought of; this check covers every order inside the model's bounds.

All paths are relative to the repository root. `Q=.agents/skills/verify-refresh-queue`.

## The promises

| Property | Plain sentence | Harm if broken |
| --- | --- | --- |
| `NoLostRefresh` | While any eligible arr activity in a folder has not been covered by a refresh that a media server accepted, `refresh_pending` or that server's `refresh_held` row still records it. | A new or renamed file never appears in Silo or Plex, and nothing retries it, not even after a restart. |
| `NoDuplicateDispatch` | Two in-flight folder dispatches never carry the same observed revisions. | While one slow request waits, every scheduler wake-up starts another identical refresh against the media server. |
| `NoPausedSend` | Neither a pending nor a held worker starts a send while paused. An answer to an earlier send can still arrive. | A saved pause lets a new scan start. |
| `EventuallyDelivered` | After resume, once every media server stays reachable, every owed refresh is delivered. | Work stays queued or held for ever even though the server is back. |

Coverage credits only the activity included in the second target check or the successful held claim. Folder refreshes may cover later activity as well. A file batch succeeds only after every eligible change is accepted. Partial transient failures retain work. New activity during delivery has its own revision.

## Does my change touch it?

CI runs `scripts/test-drift.sh` and `scripts/drift.sh --check` on every pull request. The check compares the exact covered file contents and current writer list with the sync fingerprint below. It also requires the writer list to match `expected_writers`. Even a whitespace-only edit requires a new fingerprint. CI does not run TLC.

Run the history check first. It lists commits and uncommitted edits to covered files since the sync commit, and every SQL write to the two queue tables that differs from the table below.

```sh
bash $Q/scripts/drift.sh
```

Exit 0 means nothing covered changed. Exit 1 means read each listed change against the coverage table. A change touches the model when it alters one of the rows below: what a step reads or writes, which transaction it runs in, its condition, or its order relative to the steps around it. Formatting, logging, the confirmation records themselves, and the HTTP client internals do not. For such a change, record "no effect" and explain why in the PR. Follow "Update the model for an intended change", including the model checks and new fingerprint, before CI can pass.

### Coverage: code to model

The separate `model/Destinations.tla` checks which servers a coalesced folder still owes. It takes the underlying worker and completion fences from `RefreshQueue.tla`. It represents one source revision per destination. A mixed folder needs coverage for every source owed to that destination. Go tests check this across sources, including held `music_albums` when rechecking removes every video target. The model checks one source at a time. `model/Albums.tla` opens a Lidarr row and checks the individual albums it owes. It represents a deferred new-folder request by retaining the hold. The new folder’s own HTTP and health outcomes are checked in Go. `RecordRefreshSent` saves receipts for the captured pending and held revisions with the title evidence. Replacing or retiring a row deletes its receipt. Claiming a hold rotates the worker fence in place and preserves the receipt. A resumed worker finishes local bookkeeping without repeating the accepted send. The model folds a successful reply and its committed receipt into one step, and projects holds and completion onto the current pending vector after workers join.

| Code | Destinations action |
| --- | --- |
| `savePauses` saves files and target revisions per destination | `Pause`, `Resume` |
| `queueFolder`, `pendingDestinations`, `queueArrEvent` check destination receipts before replacing a pending row | `Import`, `latest`, `retained`, `RetainOnlyOwed` |
| `RuntimeHistory.Owed`, `lockDelivery`, `recheck`, `RefreshStillDue` | `Pending`, `Due`, `Start` |
| `AdvanceConfirmation` or `ResetMismatch` queues a separate retry of the current target | `ReserveRetry` |
| `pendingTargets` checks `PendingReceipt` and older video target receipts before holding or sending. `ClaimHeldRefresh` recovers a saved answer for the current server | `Due`, `Restart` |
| `RefreshTargets` identifies a held retry and `recheck` distinguishes it from the original receipt | `RetryDue`, `Due` |
| `catalogMismatch` rechecks a manual attempt based on the catalog. `retireUnsentHeld` restores the receipt if no other delivery is due. While a list is empty the attempt stays held, as it does while the server is unavailable | `CatalogResolved`, `Complete` |
| `RecordRefreshSent`, `RecordRetrySent` and `RecordUIRefreshSent` credit the observed destination and attempt | `Accept`, `CreditAnswer` |
| `HoldPendingRefresh`, `CompleteRefresh`, `CompleteHeldRefresh`, deferred rename fallback on the original hold | `Complete`, `KeepReceipt` |
| Process restart drops outstanding HTTP calls and keeps committed evidence | `Restart` |

`model/Albums.tla` covers one Lidarr connection, one folder and one server. It separates each album's debt from the queue row that carries it.

| Code | Albums action |
| --- | --- |
| `SaveLidarrWebhook`, `queueFolder` and `pendingDestinations` add an eligible album to `destination_albums` and carry the rest | `Import`, `Merge` |
| `resetReplacedArr` deletes pending rows and leaves holds | `Replace` |
| `pendingAlbums`, `mergeHeldRefresh` move owed albums to `music_albums` | `Hold` |
| `musicDue`, `OwedAlbums`, `MusicStillDue` recheck only the owed albums. An album from a removed or replaced installation stays due | `Gone`, `Verifiable`, `Start`, `Retire` |
| `RefreshWork.record` saves a receipt, or `creditAlbums` drops the covered albums from a replaced row | `Accept` |

Each action in `RefreshQueue.tla` is one indivisible step in the code: one SQLite transaction, one read, or one step under `Service.mu`. The one exception is `HeldRecordSent`, which joins `RecordRetrySent` and `CompleteHeldRefresh`; both require the captured connection and claimed revision. An edit between the two transactions can retain already-accepted work; joining them cannot hide a lost refresh.

| Code | Model action in `$Q/model/RefreshQueue.tla` |
| --- | --- |
| `SaveGroupSettings`, `savePauses` and the gates in `internal/dispatch/groups.go` | `Pause`, `Resume`, `phase` |
| `store.queueFolder` (`internal/store/refresh.go`), inside the arr event transaction | `ArrActivity` |
| `Service.schedule` folder loop, `covered`, `revisionOf` (`internal/dispatch/dispatch.go`) | `ScheduleFolder`, `Covered`, `Reserved` |
| `refreshServer`: first `RefreshTargets` observed-vector check through `matchesPending` (`internal/store/confirmation.go`), `ErrRefreshChanged` | `FirstCheck`, `Observed` |
| `refreshServer`: `s.gate.Available` | `GateCheck` |
| `refreshServer`: `HoldPendingRefresh` when unavailable, paused or unable to verify older work | `HoldUnavailable`, `HoldFailed`, `HoldCurrent` |
| `refreshServer`: `s.db.HeldRefresh` | `ReadHeld` |
| `refreshServer`: second `RefreshTargets` observed-vector check | `SecondCheck` |
| `delivery.refresh` or all required sends in `refreshFiles` leave; accepted (nil or `silo.ErrPathNotFound`) | `SendRefresh`, `RefreshAccepted` |
| `transientRefreshFailure` then `HoldPendingRefresh` | `RefreshFailed`, `HoldFailed` |
| old-credential HTTP rejection covers no activity; completion still checks the captured fence | `RefreshRejected`, `CompleteFolder` |
| `RecordRetrySent(held)` after acceptance (`internal/store/confirmation.go`) | `RecordSent` |
| `refreshFolder` join + `store.CompleteRefresh`, including atomic connection revision and credential fences | `CompleteFolder` |
| `Service.finish` / `release`, called from `Run` (`internal/dispatch/runner.go`) | `ReleaseFolder` |
| `Service.schedule` held loop, `heldFlight` | `ScheduleHeld`, `hpc` |
| `SendHeldNow` (`internal/dispatch/manual.go`) | `SendHeldNowPressed` |
| `refreshHeld`: `PendingRefreshFolder`, `s.gate.Available` | `HeldPendingCheck`, `HeldGateCheck` |
| `store.ClaimHeldRefresh` (`internal/store/held.go`), including inactive retry deletion | `ClaimHeld` |
| `refreshHeld`: `delivery.refresh` or `refreshFiles`, accepted, transient or old-credential rejection | `HeldSend`, `HeldAccepted`, `HeldFailed`, `HeldRejected` |
| `finishHeld`: `RecordRetrySent(c, h)` then `CompleteHeldRefresh(c, h)`, with the captured connection fence | `HeldRecordSent` |
| `store.HoldPendingRefresh` + `mergeHeldRefresh` hold the captured rows that are still queued and unpaid (`unpaidPending`) | `HoldCurrent` |
| `Service.Pass`: `PendingConfirmations` read (`internal/dispatch/passes.go`) | `ReadConfirmations` |
| `passFolder`: acquire `heldFlight` before slow title reads | `BeginPass` |
| `store.AdvanceConfirmation`: pending to retry transaction, with receipt, target, endpoint, state and pending-row fences, then merge and conditional retry flag | `AdvanceRetry` |
| `deliverRetry`: read the merged hold while the pass owns `heldFlight` | `PassDelivery` |
| connection evidence revision edit, earlier title target removal or superseded pass receipt, without clearing the hold | `InvalidateRetry` |
| credential-only edit retaining observations and holds, staling captured pass, folder and held calls | `RotateCredential`, stale `AdvanceRetry`, `CompleteFolder` and `HeldRecordSent` |
| process restart: memory lost, SQLite kept | `Restart` |
| health gate answer changes | `GateFlips` |

### Writers of the queue tables

`scripts/drift.sh` keeps both lists. It scans every Go and SQL file under `internal`, tracked or untracked, except tests, for `INSERT`, `REPLACE`, `DELETE` or `UPDATE` on either table, in any case and across line breaks, and for every call to `queueFolder`, `mergeHeldRefresh`, `HoldPendingRefresh`, `CompleteRefresh`, `CompleteHeldRefresh`, `ClaimHeldRefresh`, `RecordRetrySent`, `AdvanceConfirmation`, `cancelCompareReservations`, `creditAlbums` or `retireHold`. It cannot see a table name built at run time; do not write one. A new store function that writes either table belongs in the scanner's call list. A new writer, or a writer that moved, must be added to the model or to "Not verified" below, and to the script's `expected_writers`. After changing the scanner, run `bash $Q/scripts/test-drift.sh`.

SQL writers:

| Writer | Statement | In the model |
| --- | --- | --- |
| `queueFolder` | DELETE, INSERT `refresh_pending` | `ArrActivity` |
| `CompleteRefresh` | DELETE `refresh_pending` by revision after checking every captured connection and credential in the same transaction | `CompleteFolder` |
| `HoldPendingRefresh`, `mergeHeldRefresh` | UPDATE, DELETE, INSERT `refresh_held` | `HoldCurrent` (clears the retry flag on merge) |
| `ClaimHeldRefresh` | UPDATE `refresh_held` revision | `ClaimHeld` |
| `retireHold` | DELETE the revision-matched hold and release its file receipts when no pending activity remains | `ClaimHeld`, `RecordSent`, `HeldRecordSent` |
| `AdvanceConfirmation` | merge then UPDATE `retry = TRUE` only for a missing or already-retry hold | `AdvanceRetry` |
| `SaveLibraryCompare` | compare-only UPDATE `refresh_pending`, UPDATE and DELETE `refresh_held` | not modelled |
| `ResetMismatch` | compare-only UPDATE `refresh_held` for a comparison miss | not modelled |
| `resetReplacedArr` | DELETE an arr's `refresh_pending` | Albums `Replace` |
| `creditAlbums` | UPDATE `refresh_pending` albums by revision | Albums `Accept` |

Callers of the write helpers:

| Caller | Calls | In the model |
| --- | --- | --- |
| `ClaimHeldRefresh`, `CompleteHeldRefresh`, `RecordRetrySent` | `retireHold` | `ClaimHeld`, `HeldRecordSent`, `RecordSent` |
| `RestoreManualMismatch` | `retireHold` | not modelled |
| `RefreshWork.record` | `creditAlbums` | Albums `Accept` |
| `cancelCompareReservations` | `retireHold` (compare-only) | not modelled |
| `writeGroups` (Report only turned on) | `cancelCompareReservations` | not modelled |
| `queueArrEvent`, `SaveLidarrWebhook` | `queueFolder` | `ArrActivity` |
| `refreshFolder` | `CompleteRefresh` | `CompleteFolder` |
| `passFolder` | `AdvanceConfirmation` | `AdvanceRetry` |
| `refreshServer` | `HoldPendingRefresh` (unavailable, transient failure of the original request, two eligibility checks, two inventory checks and the transport gate) | `HoldUnavailable`, `HoldFailed` |
| `refreshServer` | `RecordRetrySent`, `CompleteHeldRefresh` | `RecordSent` |
| `refreshHeld` | `ClaimHeldRefresh` | `ClaimHeld` |
| `finishHeld` | `RecordRetrySent`, `CompleteHeldRefresh` | `HeldRecordSent` |
| `HoldPendingRefresh` | `mergeHeldRefresh` | `HoldCurrent` |
| `retireUnsentHeld` (ineligible folder, compare-only hold with no targets) | `CompleteHeldRefresh` | not modelled |
| `AdvanceConfirmation` | `mergeHeldRefresh` (retry hold, preserving ordinary work) | `AdvanceRetry` |
| `ResetMismatch` | `mergeHeldRefresh` (manual hold) | not modelled |
| `SaveLibraryCompare` | `mergeHeldRefresh`, `queueFolder` (compare-only) | not modelled |
| `HoldRefresh` (tests only) | `mergeHeldRefresh` | not modelled |

The foreign keys `ON DELETE CASCADE` from `connections` (migrations 0007 and 0008) also delete rows from both tables; connection deletes are not verified.

## Run

```sh
bash $Q/scripts/check.sh              # Albums, Destinations, Pause, Safety, TwoServers, Liveness
bash $Q/scripts/check.sh Safety       # one config
python3 -I $Q/scripts/mutants.py      # each property still fails on a known break
```

`check.sh` fetches tla2tools 1.7.4 into `~/.cache/curatebrr-formal` and checks its SHA-256. It uses a local Java 11 or later, or else the pinned `eclipse-temurin:17-jre-jammy` image through Docker. It prints one block per config and exits 0 only if every config reports `Model checking completed. No error has been found.` On failure it keeps the full TLC output and prints its path.

Run `mutants.py` after any change to the model. The album mutants forget earlier albums on import, ask a replacement about an old album, or drop a hold on replacement, and each must violate `NoLostAlbum`. Reviving pending work after a replacement must violate `NoRevivedAlbum`. Keeping an album its answer covered must violate `NoPaidAlbum`. The destination mutants erase the old receipt when a rename fallback must wait, drop an in-flight answer during a paused import, drop earlier work on requeue, revive work already delivered before requeue, overwrite a frozen target on a second pause, send a superseded file, ignore a receipt across pause or restart, or apply it to a reserved retry. Erasing a receipt must violate `KeepReceipt`. Losing a carried answer must violate `CreditAnswer`. Losing work must violate `NoLostRefresh`, reviving work must violate `RetainOnlyOwed`, sending twice or sending a superseded file must violate `OnlyOwed` and dropping a retry must violate `RetryHeld`. Sending after a catalog difference resolves must violate `OnlyOwed`. Dropping the other title’s reserved attempt when one difference resolves must violate `RetryHeld`. Letting a catalog change cancel an ordinary retry must violate the action property `CatalogOnly`. The three pause mutants send pending work, send held work or discard an obligation during a pause. The first two must violate `NoPausedSend` and the last must violate `NoLostRefresh`. `complete-ignores-connection-fence` removes the combined stale-activity and connection-fence guard on pending completion. `held-complete-ignores-connection-fence` removes the captured connection guard on held completion and must lose held work after an old-credential rejection. The pending mutant's counterexample rotates a captured credential, receives a rejection that covers no activity, and consumes the pending rows. `internal/store/health.go`, which owns `currentConnection`, is in the drift fingerprint. Each mutant applies one code break to a copy of the model and must be caught; a mutant that is not caught means the model lost the ability to fail. A mutant whose text is gone from the model must be rewritten to break the same thing in the new model. `retry-merge-overwrites-ordinary` restores the old unconditional retry flag. Its counterexample reads confirmations, holds new arr activity during folder dispatch, completes the pending rows, merges the retry, invalidates it, and deletes the mixed hold without sending. An invalidated retry has no arr obligation. A valid retry is still owed.

Run the model checks on a development machine or in CI.

## Read a result

If TLC reports a violation, open the output file that `check.sh` keeps. Read the error trace one state at a time.

When a property fails, decide whether it is a real bug or a modelling error:

1. Replay the path against the code, one step per action, with the coverage table. For each step, open the code and confirm it can happen at that point: the reads and writes, the transaction boundary, and the condition.
2. If any step cannot happen in the code, for example because the code does two of the model's steps in one transaction, or checks a condition the model leaves out, the model is wrong. Fix the model to describe the code, say what was wrong, and rerun. Never weaken a property to make it pass.
3. If every step can happen, it is a bug. Report it with the path told in the code's words, the harm in one sentence, and the commit that introduced it. A Go test in `internal/dispatch` that drives the same order through a fake store or the real SQLite store is the strongest evidence. Do not change product code to make the check pass unless the user asks.

## Update the model for an intended change

1. Read the diff for each row the drift check flagged.
2. Change the matching action so it again does what the code does, from the code and before rerunning. Keep one indivisible step in the code as one action. Update the action's comment to name the code.
3. If the promise itself changed on purpose, change the property only with evidence from the change (doc comment, tests, commit message), and record the old and new wording in the PR.
4. Run `check.sh`, then `mutants.py`. Add a mutant for any new guard you modelled that a promise depends on. A guard no promise depends on goes in the list under "Not verified".
5. Update the coverage and writer tables and `expected_writers` in `scripts/drift.sh` for any changed writers.
6. After the model change, `check.sh`, and `mutants.py` pass, run `bash $Q/scripts/drift.sh --fingerprint`. Paste its output into `Sync fingerprint:` below. For a change with no model effect, record "no effect" and the reason in the PR, run both checks, then record the fingerprint.
7. Leave the sync commit as is, or move it forward on a later maintenance sweep after reviewing its history.

## What is verified

- **Albums** checks two albums, three imports, two installations, two pauses and one lost answer. `NoLostAlbum` keeps every eligible album queued until a refresh covers it, its current installation confirms it is gone, or its pending row ends with a replaced installation. `NoPaidAlbum` rejects an album that an accepted refresh already covered. TLC explored 119,800 distinct states. It leaves out three things that Go tests cover. Rows from before 0058 name no albums, and holds from before 0056 name no Lidarr either (`TestUpgradeKeepsAlbumWithoutDetail`, `TestUpgradeKeepsHoldWithoutSource`). A second Lidarr can import while a send fails (`TestFailedSendKeepsAlbumWhenAnotherSourceImports`). A connection can move between reading its albums and its address. `musicDue` compares `arr_generation`, so an answer always comes from the album's own installation, and `refreshServer` checks after the lookup that every owed row it started with is still queued. If one is gone, it sends nothing and the next pass starts over with what is left (`TestLidarrReplacedDuringRecheckIsNotAsked`, `TestLidarrReplacedAnywhereInAPassEndsPendingWork`). `Hold` also joins two transactions, the hold and the deletion of its pending row. A crash between them leaves the album in both, and one send covers both.
- **Destinations** checks one source, one folder, two destinations, three imports, one restart and up to two pauses on the first server while the other stays active. Gap history can arrive after resume. Import order captures eligibility even when timestamps tie. For each known server, `destination_revisions` stores the new or carried revision, or an empty string when excluded. Earlier rows keep `retained_servers` and the existing pause history fallback. `CreditAnswer` checks the revision of a response across a paused import. `KeepReceipt` checks that deferring a rename fallback preserves the recorded delivery for the old folder. A second pause keeps the first frozen target, matching `ON CONFLICT DO NOTHING` in `savePauses`. The earlier file may remain current or be replaced before sending. Two titles can each reserve a retry on the first server. A retry based on the catalog can become ineligible before a send without a change to the target revision. The model takes that observation as an input and keeps the other title’s reservation independent. `CatalogOnly` checks the prior kind of every attempt retired on that evidence. `OnlyOwed` excludes a repeat after a receipt unless a new attempt was reserved, and still excludes a send for a replaced target. `RetryHeld` requires that reservation to survive until acceptance, supersession or loss of its own catalog evidence. `NoLostRefresh` and `EventuallyDelivered` check retention and delivery. This projection assumes retries stay enabled. Go tests exercise disabling and re-enabling them across restart. `RetainOnlyOwed` checks that an import during a pause cannot carry forward already delivered work. TLC explored 43,288 distinct states.
- **RefreshQueue** checks one containing folder; every server's selected libraries cover it. Each server starts with one pending confirmation for an earlier, already-sent title. Modelled arr activity belongs to other titles, so it leaves that earlier target revision unchanged. A bounded connection edit or target removal makes the earlier confirmation inactive. Retry work does not increment arr activity or create an owed arr refresh.
- **Pause:** one source, one server, two events, two workers, one outage, one transient failure, one restart and one pause followed by a fair resume. An outstanding reply can finish during a pause. A pending worker stopped before sending retains work in a hold. A stopped held worker leaves its claim durable. This checks both safety and eventual delivery without symmetry reduction. TLC explored 198,795 distinct states. Safety, TwoServers and Liveness leave the group running throughout.
- **Safety:** two arr sources, one media server, three arr events, two concurrent folder dispatches, one transient failure, one gate flip, one restart, one confirmation snapshot, one evidence invalidation or credential edit. Jellyfin and Emby credential edits invalidate evidence. Other media server credential edits preserve evidence while rejecting an in-flight pass and both pending and held consumption by an old-credential result.
- **TwoServers:** Silo and Plex fanned out from the same dispatch, with two arr events and the same dispatch, failure, gate and restart bounds. Retry passes and invalidations are disabled in this config. The same fan-out bounds apply after the credential split.
- **Liveness:** `EventuallyDelivered` with two arr events, one server, the Safety bounds otherwise, and weak fairness on every step the program takes by itself. Arr activity, gate flips, restarts, transient failures, retry invalidations and the send-now button get no fairness. No symmetry, because TLC's symmetry reduction is unsound for temporal properties. TLC explored 16,081,301 distinct states.
- **Retry bounds:** Safety and Liveness allow one confirmation snapshot and one event that invalidates evidence or rotates credentials per behaviour. TwoServers disables both new actions to retain its original fan-out coverage at a tractable cost; the single-server configs cover retry interleavings and invalidation. The snapshot happens before the pass takes `heldFlight`. Folder dispatch can interleave while the pass owns that lock; held dispatch cannot. A restart forgets the snapshot but retains the confirmation and retry flag.
- **Symmetry:** sources, servers and slots are model values that no action singles out, so Safety and TwoServers check one representative per relabelling (`Symmetry` in the spec). Keep it that way: an action that names a particular source or server breaks the reduction, and those configs must then drop `SYMMETRY`.
- **Why this complements the Go tests:** at the sync commit, removing the revision match from `RecordRetrySent`'s DELETE leaves `go test ./internal/store/ ./internal/dispatch/` green, and this check fails on it in seconds.
- **Time:** the quiet period, the 30-second held cadence and Silo's 429 waits only delay steps. The model lets any step happen at any time, which includes every timing.
- **Assumptions:** an arr reports activity after the file is on disk; SQLite transactions are serializable; revisions are unique (`rand.Text()`).

## Not verified

- The exact interval calculation, mapping and file matching. Destinations treats eligibility and replacement as inputs. RefreshQueue starts with eligible activity for one folder and keeps its obligations valid. It treats a pause as affecting that entire queue. Before the model starts, the scheduler selects the active sources. `matchesPending` checks those sources in the target transaction while leaving an unrelated paused source untouched. `HoldPendingRefresh` holds only the captured rows still owed to that server (`unpaidPending`). HoldCurrent does not know which rows a server has already accepted, so `TestFailedSendSkipsPaidAlbum` covers that. Go tests cover shared folders, late events, overlapping uses, stale targets, shared polling and connection selection. The Pause configuration excludes retry creation and credential edits, which have separate coverage below.

- Individual files within a batch, receipts and scoped API decisions. `queueFiles` and `requeueFiles` persist paths in the same transactions as activity and retry. `RecordFileDelivery` marks individual accepted revisions. Folder workers serialize file batches and ordinary deliveries per server and folder. The model allows more overlap and treats each batch as a single attempt. Go tests cover partial delivery, held restart and permission errors.

- Retry HTTP details (`retryRefresh`, fallback folders, and retry receipt timestamps), compare-only holds (`SaveLibraryCompare`, `ResetMismatch` and `cancelCompareReservations`), the initial manual selection (`RefreshNow`) and the receipt contents restored by `RestoreManualMismatch`. Destinations checks which reserved attempts still require a send. Go tests cover the catalog date, library, source, paths, sizes and exact restoration across restart. They also check mapped automatic retry receipts and exact stored-record checks when a replacement keeps the shared target revision. Clearing a superseded receipt’s target revision makes the observation inactive for the existing revision checks. A superseded owner reservation reverts to its terminal receipt before the revision changes. The receipt supplies history and unchanged files’ confirmation dates until fresh evidence replaces it. A new owner attempt can reserve a different revision only while the same files still support a mismatch. An accepted owner retry uses the current files captured before delivery. First and report-only comparisons carry forward dates for unchanged files separately from their current differences. When one disproves a confirmation, it stores the earlier receipt with the difference and keeps the target revision that recorded the delivery, so no queue step sees new work. A comparison that finds every file of a refreshed miss replaces it with a confirmation that keeps the miss as its earlier receipt. It keeps the delivery’s target revision while that target is current, and otherwise names the target it answered without claiming a delivery, so queued work stays owed. A compare-only send for another server skips that title. A comparison that finds a confirmed file on neither side adds `retired:` to the receipt's target revision. Dispatch and pauses still read it as that delivery, so shared folders owe nothing new, and a later difference or match restores the revision. A list without files, from an arr or a selected library, adds, renews and retires no compare-only work. A match leaves an owner reservation in place. Go tests cover rejection, retirement, renamed paths and sibling files. The model treats the superseded observation as inactive. It does not follow a replacement pass on the same title. Go tests cover the retry option. The shared retry flag rule is modelled. The compare-only flag and its send eligibility are not.
- Individual stale-send and quiet-period guards are not negative controls: the `ClaimHeldRefresh` revision and pending-row fences, the stale activity result that keeps `CompleteRefresh` from running on its own, and the observed-activity checks (`FirstCheck`, `SecondCheck`). The atomic `CompleteRefresh` connection fence is a negative control through `complete-ignores-connection-fence`, which drops pending work after an old-credential rejection. That mutant removes both stale activity and connection fencing together; it does not isolate the stale-activity guard. The atomic `CompleteHeldRefresh` connection fence has its own `held-complete-ignores-connection-fence` negative control. In particular, the model reads the retry flag from the revision-matched row instead of retaining a separate flag snapshot in the held worker. That abstraction is valid with the revision fence present; it cannot establish what happens if that fence is removed.
- Which failures count as transient. The model chooses failure or acceptance freely; `transientRefreshFailure` and `refreshRetryGuard` (`internal/dispatch/rate_limit.go`) decide it in the code. A change that makes a transient failure count as accepted loses the refresh and still passes.
- Current-credential rejections that are not transient. The code consumes them by policy; their queue transitions match acceptance, so the model treats them as accepted. Old-credential rejections instead use `RefreshRejected` or `HeldRejected`, which cover no activity and rely on the atomic completion fences.
- The credential fence on `AdvanceConfirmation` rejects a pass begun with the old token without invalidating its observation. `RotateCredential` models that rejection with a stale pass state. The queue properties do not depend on this guard, so it has no queue-property mutant; Go tests cover the rejected commit and a fresh pass. The post-HTTP `currentRefreshConnection` checks keep pending or held work for a fresh credential attempt, like the existing stale-send paths. `CompleteRefresh` also checks both captured connection revisions atomically when consuming pending rows, including a rotation after that post-HTTP check. `CompleteHeldRefresh` checks both captured revisions in its delete transaction as well; `RotateCredential` stales held workers and `HeldRejected` reaches that terminal write without covering activity.
- The `RefreshTargets` fence after the claim in `refreshHeld` (`store.ErrRefreshChanged`). It ends the attempt and keeps its rows, so the code keeps work the model may complete. A trace of this path found no lost refresh, but the model does not check it. The two `refreshServer` fences are `FirstCheck` and `SecondCheck`. The later check of the owed rows after `musicDue` also ends the attempt and keeps its rows. The model leaves it out, and Go tests cover it.
- Eligibility and library selection (`connections.EligiblePath`), connection deletes, and `resetReplacedArr`, which drops an arr's pending rows on purpose. Only Albums models that step. Connection edits and target removals are modelled only as invalidation of the earlier confirmation; their other effects are outside the model.
- Storage errors. They only leave rows queued for the next attempt.
- More than one folder, more events, dispatches or servers than the bounds above, and the HTTP clients themselves.
- Album confirmation (`recordAlbumsSent`, `RunAlbumChecks`, `CheckAlbums`). It reads and writes only `album_checks`, `album_confirmations` and `plex_guids`, never a queue table, `inFlight` or `heldFlight`.

## Sync

The models include pauses before a send, during an outstanding call and across a second import to the same folder. A settings save never consumes a modelled pending or held obligation. Turning on Report only cancels only compare-only holds that the owner reserved, and returns each title to its miss.

Sync commit: `root`

Sync fingerprint: 77b91579db8e653d09a94558c28eeb6a1a6e7986d7512784d76fedbd57222fa7

The history check resolves `root` to the initial commit. After a later maintenance sweep, replace it with the full commit SHA you verified.

The fingerprint is CI's merge gate. It hashes each covered file's contents in the script's fixed order, separated by NUL bytes, then the sorted scanner output over every non-test Go and SQL file under `internal`. It contains no file metadata or absolute checkout paths. It survives squash merges because it depends on content rather than a branch commit SHA.

For an intended change, update the model or record "no effect", run `check.sh`, run `mutants.py`, then record `scripts/drift.sh --fingerprint`. Keep the sync commit unchanged during the PR. Move it forward on a later sweep only after reading every change that `scripts/drift.sh` lists, confirming the model describes that commit, and rerunning both checks.
