---------------------------- MODULE RefreshQueue ----------------------------
(***************************************************************************)
(* The durable refresh queue behind curatebrr's targeted refreshes, for    *)
(* one containing folder.                                                  *)
(*                                                                         *)
(* Promise (NoLostRefresh): when an arr reports activity in a folder, each *)
(* media server either receives a refresh sent after that activity, or     *)
(* curatebrr still records the covered refresh durably, in refresh_pending or *)
(* in that server's refresh_held row.                                      *)
(*                                                                         *)
(* Each action below is one indivisible step in the code: one SQLite       *)
(* transaction, one read, or one in-memory step under Service.mu. The      *)
(* comment on each action names the code it stands for. Paths are relative *)
(* to the repository root.                                                 *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets, TLC

CONSTANTS
    ExercisePause,
    Sources,      \* arr connections (Radarr, Sonarr, Lidarr) reporting activity in the folder
    Servers,      \* eligible media-server connections for the folder or changed files
    Slots,        \* how many folder dispatches may be in flight at once (model bound)
    MaxActivity,  \* arr webhook/poll events in one behaviour (model bound)
    MaxFailures,  \* transient refresh failures (unreachable, 429, deferred) in one behaviour
    MaxOutages,   \* availability flips of the health gate in one behaviour
    MaxCrashes,   \* process restarts in one behaviour
    MaxRetryPasses, \* confirmation snapshots in one behaviour
    MaxInvalidations \* connection edits / target removals in one behaviour

None == 0

VARIABLES
    phase,
    \* --- durable state (SQLite) ---
    pending,   \* refresh_pending: [Sources -> revision or None]; one row per source and folder.
               \* The code's revision is rand.Text(); only uniqueness matters, so the
               \* model uses the number of the activity that wrote the row.
    held,      \* refresh_held: [Servers -> revision or None]; one row per server and folder
    hretry,    \* refresh_held.retry: only pure retry work may carry TRUE
    confirmation, \* one earlier title per server: pending, retry, or inactive
    ppc,       \* pass snapshot and heldFlight ownership: idle, listed, reading, stale, deliver
    passReads, invalidations, \* bounded pass reads and environment invalidations
    hgen,      \* [Servers -> last held revision issued], standing in for rand.Text()
    \* --- environment ---
    avail,     \* [Servers -> BOOLEAN]: what health's Availability gate answers right now
    \* --- folder dispatch workers (schedule -> refreshFolder -> refreshServer) ---
    wstate,    \* [Slots -> {"free","busy","joined"}]; busy/joined rows count in Service.inFlight
    wrows,     \* [Slots -> rows observed by schedule]: the group's <<source, revision>> pairs
    wpc,       \* [Slots -> [Servers -> step]]: where each refreshServer goroutine is
    wstale,    \* [Slots -> [Servers -> BOOLEAN]]: stale activity or captured connection fence
    wheld,     \* [Slots -> [Servers -> held revision read before sending, or None]]
    wsnap,     \* ghost: [Slots -> [Servers -> last activity included in the delivery snapshot]]
    \* --- held delivery workers (schedule's held loop / SendHeldNow -> refreshHeld) ---
    hpc,       \* [Servers -> step]; anything but "idle" means heldFlight[server:folder]
    hrev,      \* [Servers -> held revision this delivery owns]
    hstale,    \* captured held-worker connection or credential has changed
    hsnap,     \* ghost: [Servers -> last activity included in the delivery snapshot]
    \* --- ghost bookkeeping ---
    covered,   \* ghost: [Servers -> last activity covered by a refresh the server accepted].
               \* Each batch covers its snapshot and earlier events, so the
               \* activity a server still owes is exactly covered[v]+1 .. acts.
    acts, failures, outages, crashes

durable  == <<pending, held, hgen, hretry>>
folderW  == <<wstate, wrows, wpc, wstale, wheld, wsnap>>
heldW    == <<hpc, hrev, hsnap, hstale>>
budgets  == <<acts, failures, outages, crashes>>
retryState == <<confirmation, ppc, passReads, invalidations>>
vars     == <<retryState, pending, held, hgen, hretry, avail, wstate, wrows, wpc, wstale, wheld, wsnap,
              hpc, hrev, hsnap, hstale, covered, acts, failures, outages, crashes>>

-----------------------------------------------------------------------------
(* Derived views of the code's state *)

\* The folder's refresh_pending rows, as <<ConnectionID, Revision>> pairs.
CurrentRows == {<<s, pending[s]>> : s \in {x \in Sources : pending[x] # None}}

\* The observed-vector check in store.RefreshTargets: rows exist, and every current row is one we observed.
\* Rows may have shrunk; new or changed activity is never "observed".
Observed(obs) == CurrentRows # {} /\ CurrentRows \subseteq obs

\* Service.inFlight[revisionOf(row)] > 0: reserved from schedule until finish.
Reserved(r) == \E w \in Slots : wstate[w] # "free" /\ r \in wrows[w]

\* Service.covered(rows)
Covered(rows) == \A r \in rows : Reserved(r)

FreshPc    == [v \in Servers |-> "idle"]
FreshStale == [v \in Servers |-> FALSE]
FreshHeld  == [v \in Servers |-> None]
FreshSnap  == [v \in Servers |-> 0]

Max(a, b) == IF a > b THEN a ELSE b

\* Activity committed that the server has not yet received a refresh for.
Owes(v) == covered[v] < acts

-----------------------------------------------------------------------------
Init ==
    /\ phase = "running"
    /\ pending = [s \in Sources |-> None]
    /\ held = [v \in Servers |-> None]
    /\ hretry = [v \in Servers |-> FALSE]
    /\ confirmation = [v \in Servers |-> "pending"]
    /\ ppc = [v \in Servers |-> "idle"]
    /\ passReads = 0 /\ invalidations = 0
    /\ hgen = [v \in Servers |-> 0]
    /\ avail \in [Servers -> BOOLEAN]
    /\ wstate = [w \in Slots |-> "free"]
    /\ wrows = [w \in Slots |-> {}]
    /\ wpc = [w \in Slots |-> FreshPc]
    /\ wstale = [w \in Slots |-> FreshStale]
    /\ wheld = [w \in Slots |-> FreshHeld]
    /\ wsnap = [w \in Slots |-> FreshSnap]
    /\ hpc = [v \in Servers |-> "idle"]
    /\ hrev = [v \in Servers |-> None]
    /\ hsnap = [v \in Servers |-> 0]
    /\ hstale = [v \in Servers |-> FALSE]
    /\ covered = [v \in Servers |-> 0]
    /\ acts = 0 /\ failures = 0 /\ outages = 0 /\ crashes = 0

-----------------------------------------------------------------------------
(* Environment *)

\* store.queueFolder inside the arr event transaction (internal/store/refresh.go):
\* DELETE this source's row for the folder, INSERT a fresh revision.
ArrActivity(s) ==
    /\ phase # "paused"
    /\ acts < MaxActivity
    /\ pending' = [pending EXCEPT ![s] = acts + 1]
    /\ acts' = acts + 1
    /\ UNCHANGED <<retryState, hretry, held, hgen, avail, folderW, heldW, covered, failures, outages, crashes>>

\* health's Availability gate changes its answer (outage threshold or recovery).
GateFlips(v) ==
    /\ outages < MaxOutages
    /\ avail' = [avail EXCEPT ![v] = ~avail[v]]
    /\ outages' = outages + 1
    /\ UNCHANGED <<retryState, durable, folderW, heldW, covered, acts, failures, crashes>>

\* The process stops and starts again. Memory (inFlight, heldFlight, goroutines,
\* requests in flight) is gone; SQLite is not. Service.Run resumes from the queue.
Restart ==
    /\ crashes < MaxCrashes
    /\ crashes' = crashes + 1
    /\ ppc' = [v \in Servers |-> "idle"]
    /\ wstate' = [w \in Slots |-> "free"]
    /\ wrows' = [w \in Slots |-> {}]
    /\ wpc' = [w \in Slots |-> FreshPc]
    /\ wstale' = [w \in Slots |-> FreshStale]
    /\ wheld' = [w \in Slots |-> FreshHeld]
    /\ wsnap' = [w \in Slots |-> FreshSnap]
    /\ hpc' = [v \in Servers |-> "idle"]
    /\ hrev' = [v \in Servers |-> None]
    /\ hsnap' = [v \in Servers |-> 0]
    /\ hstale' = [v \in Servers |-> FALSE]
    /\ UNCHANGED <<confirmation, passReads, invalidations, durable, avail, covered, acts, failures, outages>>

-----------------------------------------------------------------------------
(* Folder dispatch: Service.schedule, refreshFolder, refreshServer, finish *)
(* (internal/dispatch/dispatch.go). The quiet period only delays a step,   *)
(* so the model lets schedule fire at any time, which covers every timing. *)

SetPc(w, v, step) == wpc' = [wpc EXCEPT ![w][v] = step]

\* store.HoldPendingRefresh: one transaction that merges a new held revision
\* while any row this attempt observed is still current. CompleteFolder deletes
\* those rows even when another source has added newer activity.
\* mergeHeldRefresh DELETEs and INSERTs, clearing retry even on a retry hold.
HoldCurrent(v, obs) ==
    IF obs \cap CurrentRows # {}
    THEN /\ held' = [held EXCEPT ![v] = hgen[v] + 1]
         /\ hretry' = [hretry EXCEPT ![v] = FALSE]
         /\ hgen' = [hgen EXCEPT ![v] = hgen[v] + 1]
    ELSE UNCHANGED <<held, hgen, hretry>>

\* schedule: under Service.mu, read PendingRefreshes, skip a covered group,
\* reserve its revisions in inFlight and start refreshFolder.
ScheduleFolder(w) ==
    /\ phase # "paused"
    /\ wstate[w] = "free"
    /\ CurrentRows # {}
    /\ ~Covered(CurrentRows)
    /\ wstate' = [wstate EXCEPT ![w] = "busy"]
    /\ wrows' = [wrows EXCEPT ![w] = CurrentRows]
    /\ wpc' = [wpc EXCEPT ![w] = [v \in Servers |-> "check1"]]
    /\ UNCHANGED <<retryState, durable, avail, wstale, wheld, wsnap, heldW, covered, budgets>>

\* refreshServer: first RefreshTargets, whose transaction returns ErrRefreshChanged
\* unless the observed vector still holds.
FirstCheck(w, v) ==
    /\ wstate[w] = "busy" /\ wpc[w][v] = "check1"
    /\ IF Observed(wrows[w])
       THEN SetPc(w, v, "gate") /\ UNCHANGED wstale
       ELSE SetPc(w, v, "done") /\ wstale' = [wstale EXCEPT ![w][v] = TRUE]
    /\ UNCHANGED <<retryState, durable, avail, wrows, wstate, wheld, wsnap, heldW, covered, budgets>>

\* refreshServer: s.gate.Available(ctx, connection).
GateCheck(w, v) ==
    /\ wstate[w] = "busy" /\ wpc[w][v] = "gate"
    /\ SetPc(w, v, IF avail[v] THEN "heldread" ELSE "hold")
    /\ UNCHANGED <<retryState, durable, avail, wrows, wstate, wstale, wheld, wsnap, heldW, covered, budgets>>

\* refreshServer, unavailable: HoldPendingRefresh, then serverResult{}.
HoldUnavailable(w, v) ==
    /\ wstate[w] = "busy" /\ wpc[w][v] = "hold"
    /\ HoldCurrent(v, wrows[w])
    /\ SetPc(w, v, "done")
    /\ UNCHANGED <<retryState, pending, avail, wrows, wstate, wstale, wheld, wsnap, heldW, covered, budgets>>

\* refreshServer: s.db.HeldRefresh(ctx, id, folder), the older hold this send also covers.
ReadHeld(w, v) ==
    /\ wstate[w] = "busy" /\ wpc[w][v] = "heldread"
    /\ wheld' = [wheld EXCEPT ![w][v] = held[v]]
    /\ SetPc(w, v, "check2")
    /\ UNCHANGED <<retryState, durable, avail, wrows, wstate, wstale, wsnap, heldW, covered, budgets>>

\* refreshServer: second RefreshTargets vector check, just before HTTP.
SecondCheck(w, v) ==
    /\ wstate[w] = "busy" /\ wpc[w][v] = "check2"
    /\ IF Observed(wrows[w])
       THEN SetPc(w, v, "send") /\ UNCHANGED wstale
       ELSE SetPc(w, v, "done") /\ wstale' = [wstale EXCEPT ![w][v] = TRUE]
    /\ wsnap' = [wsnap EXCEPT ![w][v] = acts]
    /\ UNCHANGED <<retryState, durable, avail, wrows, wstate, wheld, heldW, covered, budgets>>

\* Folder refresh or the complete changed-file batch leaves.
\* Only credit activity visible at SecondCheck, even for folder refreshes.
SendRefresh(w, v) ==
    /\ wstate[w] = "busy" /\ wpc[w][v] = "send"
    /\ SetPc(w, v, IF phase = "paused" THEN "failhold" ELSE "await")
    /\ UNCHANGED <<retryState, durable, avail, wrows, wstate, wstale, wheld, wsnap, heldW, covered, budgets>>

\* The media server accepts (nil or silo.ErrPathNotFound).
RefreshAccepted(w, v) ==
    /\ wstate[w] = "busy" /\ wpc[w][v] = "await"
    /\ covered' = [covered EXCEPT ![v] = Max(covered[v], wsnap[w][v])]
    /\ SetPc(w, v, "record")
    /\ UNCHANGED <<retryState, durable, avail, wrows, wstate, wstale, wheld, wsnap, heldW, budgets>>

\* An old-credential rejection (for example HTTP 401) covers no activity.
\* CompleteRefresh must reject its captured fence even if rotation lands
\* after refreshServer's post-HTTP check and before the completion transaction.
RefreshRejected(w, v) ==
    /\ wstate[w] = "busy" /\ wpc[w][v] = "await" /\ wstale[w][v]
    /\ SetPc(w, v, "done")
    /\ UNCHANGED <<retryState, durable, avail, wrows, wstate, wstale, wheld, wsnap, heldW, covered, budgets>>

\* transientRefreshFailure: unreachable, 429 exhausted, or errRefreshDeferred.
RefreshFailed(w, v) ==
    /\ wstate[w] = "busy" /\ wpc[w][v] = "await"
    /\ failures < MaxFailures
    /\ failures' = failures + 1
    /\ SetPc(w, v, "failhold")
    /\ UNCHANGED <<retryState, durable, avail, wrows, wstate, wstale, wheld, wsnap, heldW, covered, acts, outages, crashes>>

\* After acceptance: RecordRetrySent(held) deletes the held row read before the
\* send, only if its revision is unchanged (internal/store/confirmation.go).
RecordSent(w, v) ==
    /\ wstate[w] = "busy" /\ wpc[w][v] = "record"
    /\ IF wheld[w][v] # None /\ held[v] = wheld[w][v]
       THEN /\ held' = [held EXCEPT ![v] = None]
            /\ hretry' = [hretry EXCEPT ![v] = FALSE]
       ELSE UNCHANGED <<held, hretry>>
    /\ SetPc(w, v, "done")
    /\ UNCHANGED <<retryState, pending, hgen, avail, wrows, wstate, wstale, wheld, wsnap, heldW, covered, budgets>>

\* After a transient failure: HoldPendingRefresh(connection, group.rows).
HoldFailed(w, v) ==
    /\ wstate[w] = "busy" /\ wpc[w][v] = "failhold"
    /\ HoldCurrent(v, wrows[w])
    /\ SetPc(w, v, "done")
    /\ UNCHANGED <<retryState, pending, avail, wrows, wstate, wstale, wheld, wsnap, heldW, covered, budgets>>

\* refreshFolder after requests.Wait(): CompleteRefresh checks every captured
\* connection revision and credential_revision in the same transaction as
\* deletion of the observed (source, folder, revision) rows. Stale activity
\* also prevents completion. Rotation can stale a finished worker until this step.
CompleteFolder(w) ==
    /\ wstate[w] = "busy"
    /\ \A v \in Servers : wpc[w][v] = "done"
    /\ wstate' = [wstate EXCEPT ![w] = "joined"]
    /\ IF \A v \in Servers : ~wstale[w][v]
       THEN pending' = [s \in Sources |->
                            IF <<s, pending[s]>> \in wrows[w] THEN None ELSE pending[s]]
       ELSE UNCHANGED pending
    /\ UNCHANGED <<retryState, hretry, held, hgen, avail, wrows, wpc, wstale, wheld, wsnap, heldW, covered, budgets>>

\* Run receives the result and calls finish -> release: inFlight drops the rows.
ReleaseFolder(w) ==
    /\ wstate[w] = "joined"
    /\ wstate' = [wstate EXCEPT ![w] = "free"]
    /\ wrows' = [wrows EXCEPT ![w] = {}]
    /\ wpc' = [wpc EXCEPT ![w] = FreshPc]
    /\ wstale' = [wstale EXCEPT ![w] = FreshStale]
    /\ wheld' = [wheld EXCEPT ![w] = FreshHeld]
    /\ wsnap' = [wsnap EXCEPT ![w] = FreshSnap]
    /\ UNCHANGED <<retryState, durable, avail, heldW, covered, budgets>>

-----------------------------------------------------------------------------
(* Held delivery: schedule's held loop, SendHeldNow, refreshHeld *)
(* (internal/dispatch/dispatch.go, internal/dispatch/manual.go).   *)

SetH(v, step) == hpc' = [hpc EXCEPT ![v] = step]

\* schedule: a held row whose folder has no pending rows and no heldFlight.
\* schedule reads PendingRefreshes and HeldRefreshes in separate queries, so
\* activity can land between them; SendHeldNowPressed covers that case too.
ScheduleHeld(v) ==
    /\ phase # "paused"
    /\ hpc[v] = "idle" /\ held[v] # None /\ CurrentRows = {}
    /\ hrev' = [hrev EXCEPT ![v] = held[v]]
    /\ SetH(v, "pendcheck")
    /\ hstale' = [hstale EXCEPT ![v] = FALSE]
    /\ UNCHANGED <<retryState, durable, avail, folderW, hsnap, covered, budgets>>

\* SendHeldNow (the web UI's send-now): any held row without heldFlight.
SendHeldNowPressed(v) ==
    /\ phase # "paused"
    /\ hpc[v] = "idle" /\ held[v] # None
    /\ hrev' = [hrev EXCEPT ![v] = held[v]]
    /\ SetH(v, "pendcheck")
    /\ hstale' = [hstale EXCEPT ![v] = FALSE]
    /\ UNCHANGED <<retryState, durable, avail, folderW, hsnap, covered, budgets>>

\* refreshHeld: PendingRefreshFolder; new activity owns the folder, so give up.
HeldPendingCheck(v) ==
    /\ hpc[v] = "pendcheck"
    /\ SetH(v, IF CurrentRows # {} THEN "finish" ELSE "gate")
    /\ UNCHANGED <<retryState, durable, avail, folderW, hrev, hsnap, hstale, covered, budgets>>

\* refreshHeld: s.gate.Available.
HeldGateCheck(v) ==
    /\ hpc[v] = "gate"
    /\ SetH(v, IF avail[v] THEN "claim" ELSE "finish")
    /\ UNCHANGED <<retryState, durable, avail, folderW, hrev, hsnap, hstale, covered, budgets>>

\* store.ClaimHeldRefresh: one transaction. The held revision must be the one
\* scheduled. An inactive pure retry is deleted before checking pending rows;
\* otherwise the folder must have no pending rows and a new revision fences it.
\* The revision match makes the row's retry flag equal to the caller's h.Retry.
ClaimHeld(v) ==
    /\ hpc[v] = "claim"
    /\ IF held[v] = hrev[v]
       THEN IF hretry[v] /\ confirmation[v] # "retry"
            THEN /\ held' = [held EXCEPT ![v] = None]
                 /\ hretry' = [hretry EXCEPT ![v] = FALSE]
                 /\ SetH(v, "finish")
                 /\ UNCHANGED <<hrev, hgen>>
            ELSE IF CurrentRows = {}
                 THEN /\ held' = [held EXCEPT ![v] = hgen[v] + 1]
                      /\ hrev' = [hrev EXCEPT ![v] = hgen[v] + 1]
                      /\ hgen' = [hgen EXCEPT ![v] = hgen[v] + 1]
                      /\ SetH(v, "send")
                      /\ UNCHANGED hretry
                 ELSE /\ SetH(v, "finish")
                      /\ UNCHANGED <<held, hretry, hrev, hgen>>
       ELSE /\ SetH(v, "finish")
            /\ UNCHANGED <<held, hretry, hrev, hgen>>
    /\ hsnap' = [hsnap EXCEPT ![v] = acts]
    /\ UNCHANGED <<retryState, pending, avail, folderW, hstale, covered, budgets>>

\* Credit only work visible at claim. A partial delivery retains the hold.
HeldSend(v) ==
    /\ hpc[v] = "send"
    /\ SetH(v, IF phase = "paused" THEN "finish" ELSE "await")
    /\ UNCHANGED <<retryState, durable, avail, folderW, hrev, hsnap, hstale, covered, budgets>>

HeldAccepted(v) ==
    /\ hpc[v] = "await"
    /\ covered' = [covered EXCEPT ![v] = Max(covered[v], hsnap[v])]
    /\ SetH(v, "record")
    /\ UNCHANGED <<retryState, durable, avail, folderW, hrev, hsnap, hstale, budgets>>

\* An old-connection rejection covers no activity. It can arrive before the
\* post-HTTP check, or an edit can land after that check and before completion.
HeldRejected(v) ==
    /\ hpc[v] = "await" /\ hstale[v]
    /\ SetH(v, "record")
    /\ UNCHANGED <<retryState, durable, avail, folderW, hrev, hsnap, hstale, covered, budgets>>

\* Transient failure: the claimed row stays durable for the next attempt.
HeldFailed(v) ==
    /\ hpc[v] = "await"
    /\ failures < MaxFailures
    /\ failures' = failures + 1
    /\ SetH(v, "finish")
    /\ UNCHANGED <<retryState, durable, avail, folderW, hrev, hsnap, hstale, covered, acts, outages, crashes>>

\* RecordRetrySent(h) then CompleteHeldRefresh(h): two transactions joined into
\* one action. Both require the captured connection and claimed held revision.
\* An edit between them retains work that the joined step may already consume;
\* acceptance has covered that work, so this cannot weaken NoLostRefresh.
HeldRecordSent(v) ==
    /\ hpc[v] = "record"
    /\ IF ~hstale[v] /\ held[v] = hrev[v]
       THEN /\ held' = [held EXCEPT ![v] = None]
            /\ hretry' = [hretry EXCEPT ![v] = FALSE]
       ELSE UNCHANGED <<held, hretry>>
    /\ SetH(v, "finish")
    /\ UNCHANGED <<retryState, pending, hgen, avail, folderW, hrev, hsnap, hstale, covered, budgets>>

\* finish: heldFlight[key] is cleared.
HeldRelease(v) ==
    /\ hpc[v] = "finish"
    /\ SetH(v, "idle")
    /\ hrev' = [hrev EXCEPT ![v] = None]
    /\ hsnap' = [hsnap EXCEPT ![v] = 0]
    /\ UNCHANGED <<retryState, durable, avail, folderW, hstale, covered, budgets>>

-----------------------------------------------------------------------------
(* Confirmation passes: an earlier title has an already-sent observation.   *)
(* ArrActivity concerns other titles, so it does not change that target's   *)
(* revision. Endpoint/target invalidation below fences AdvanceConfirmation. *)

\* Service.Pass reads PendingConfirmations before any slow title HTTP reads.
\* Its SQL skips folders with refresh_pending rows or this server's held row.
ReadConfirmations(v) ==
    /\ phase # "paused"
    /\ ppc[v] = "idle" /\ confirmation[v] = "pending"
    /\ CurrentRows = {} /\ held[v] = None
    /\ passReads < MaxRetryPasses
    /\ ppc' = [ppc EXCEPT ![v] = "listed"]
    /\ passReads' = passReads + 1
    /\ UNCHANGED <<confirmation, invalidations, durable, avail, folderW, heldW, covered, budgets>>

\* passFolder takes heldFlight, which does not block refreshServer.
BeginPass(v) ==
    /\ phase # "paused"
    /\ ppc[v] = "listed" /\ hpc[v] = "idle"
    /\ ppc' = [ppc EXCEPT ![v] = "reading"]
    /\ SetH(v, "pass")
    /\ UNCHANGED <<confirmation, passReads, invalidations, durable, avail, folderW, hrev, hsnap, hstale, covered, budgets>>

\* AdvanceConfirmation pending->retry is one SQLite transaction. The old
\* state and endpoint/target revision must still match; no pending folder rows.
\* An existing ordinary (including compare-only) hold must remain ordinary.
AdvanceRetry(v) ==
    /\ ppc[v] \in {"reading", "stale"} /\ hpc[v] = "pass"
    /\ IF ppc[v] = "reading" /\ confirmation[v] = "pending" /\ CurrentRows = {}
       THEN /\ held' = [held EXCEPT ![v] = hgen[v] + 1]
            /\ hgen' = [hgen EXCEPT ![v] = hgen[v] + 1]
            /\ hretry' = [hretry EXCEPT ![v] = (held[v] = None \/ hretry[v])]
            /\ confirmation' = [confirmation EXCEPT ![v] = "retry"]
            /\ ppc' = [ppc EXCEPT ![v] = "deliver"]
            /\ UNCHANGED hpc
       ELSE /\ ppc' = [ppc EXCEPT ![v] = "idle"]
            /\ SetH(v, "finish")
            /\ UNCHANGED <<held, hgen, hretry, confirmation>>
    /\ UNCHANGED <<passReads, invalidations, pending, avail, folderW, hrev, hsnap, hstale, covered, budgets>>

\* deliverRetry reads the merged held row while passFolder still owns heldFlight.
PassDelivery(v) ==
    /\ ppc[v] = "deliver" /\ hpc[v] = "pass"
    /\ hstale' = [hstale EXCEPT ![v] = FALSE]
    /\ ppc' = [ppc EXCEPT ![v] = "idle"]
    /\ hrev' = [hrev EXCEPT ![v] = held[v]]
    /\ SetH(v, IF held[v] = None THEN "finish" ELSE "pendcheck")
    /\ UNCHANGED <<confirmation, passReads, invalidations, durable, avail, folderW, hsnap, covered, budgets>>

\* Connection revision changes or the earlier title's target is removed.
\* Neither event deletes refresh_held; an obsolete pure retry may be dropped.
InvalidateRetry(v) ==
    /\ confirmation[v] # "inactive" /\ invalidations < MaxInvalidations
    /\ confirmation' = [confirmation EXCEPT ![v] = "inactive"]
    /\ invalidations' = invalidations + 1
    /\ UNCHANGED <<ppc, passReads, durable, avail, folderW, heldW, covered, budgets>>

\* Token-only edits retain the observation and retry identity. A pass whose
\* HTTP started before the edit fails the credential fence at AdvanceRetry.
\* Folder dispatch captures its connection before FirstCheck; the atomic
\* completion fence retains pending rows for any old-credential result. Held
\* workers capture before their pending check and fence terminal deletion too.
RotateCredential(v) ==
    /\ invalidations < MaxInvalidations
    /\ ppc' = [ppc EXCEPT ![v] = IF @ = "reading" THEN "stale" ELSE @]
    /\ invalidations' = invalidations + 1
    /\ wstale' = [w \in Slots |-> [v2 \in Servers |->
            IF v2 = v /\ wstate[w] = "busy" THEN TRUE ELSE wstale[w][v2]]]
    /\ hstale' = [hstale EXCEPT ![v] = IF hpc[v] # "idle" THEN TRUE ELSE @]
    /\ UNCHANGED <<confirmation, passReads, durable, avail, wstate, wrows, wpc, wheld, wsnap, hpc, hrev, hsnap, covered, budgets>>

-----------------------------------------------------------------------------
\* Nothing queued, nothing in flight: a correct end state, not a deadlock.
Quiescent ==
    /\ \A w \in Slots : wstate[w] = "free"
    /\ \A v \in Servers : hpc[v] = "idle" /\ ppc[v] = "idle"
    /\ CurrentRows = {}
    /\ \A v \in Servers : held[v] = None
    /\ UNCHANGED vars

FolderStep(w) ==
    \/ ScheduleFolder(w) \/ CompleteFolder(w) \/ ReleaseFolder(w)
    \/ \E v \in Servers :
        \/ FirstCheck(w, v) \/ GateCheck(w, v) \/ HoldUnavailable(w, v) \/ ReadHeld(w, v)
        \/ SecondCheck(w, v) \/ SendRefresh(w, v) \/ RefreshAccepted(w, v)
        \/ RefreshRejected(w, v) \/ RefreshFailed(w, v) \/ RecordSent(w, v) \/ HoldFailed(w, v)

HeldStep(v) ==
    \/ ScheduleHeld(v) \/ SendHeldNowPressed(v) \/ HeldPendingCheck(v) \/ HeldGateCheck(v)
    \/ ClaimHeld(v) \/ HeldSend(v) \/ HeldAccepted(v) \/ HeldRejected(v) \/ HeldFailed(v)
    \/ HeldRecordSent(v) \/ HeldRelease(v)

Work ==
    \/ \E s \in Sources : ArrActivity(s)
    \/ \E v \in Servers : GateFlips(v)
    \/ Restart
    \/ \E w \in Slots : FolderStep(w)
    \/ \E v \in Servers : HeldStep(v)
    \/ \E v \in Servers : ReadConfirmations(v) \/ BeginPass(v) \/ AdvanceRetry(v) \/ PassDelivery(v) \/ InvalidateRetry(v) \/ RotateCredential(v)
    \/ Quiescent

\* Every step the program takes on its own eventually happens if it stays possible.
\* Arr activity, gate flips, restarts, transient failures and the send-now button
\* and retry invalidations are the world's choices and get no fairness.
Fairness ==
    /\ \A w \in Slots :
        /\ WF_vars(ScheduleFolder(w)) /\ WF_vars(CompleteFolder(w)) /\ WF_vars(ReleaseFolder(w))
        /\ \A v \in Servers :
            /\ WF_vars(FirstCheck(w, v)) /\ WF_vars(GateCheck(w, v)) /\ WF_vars(HoldUnavailable(w, v))
            /\ WF_vars(ReadHeld(w, v)) /\ WF_vars(SecondCheck(w, v)) /\ WF_vars(SendRefresh(w, v))
            /\ WF_vars(RefreshAccepted(w, v)) /\ WF_vars(RecordSent(w, v)) /\ WF_vars(HoldFailed(w, v))
    /\ \A v \in Servers :
        /\ WF_vars(ScheduleHeld(v)) /\ WF_vars(HeldPendingCheck(v)) /\ WF_vars(HeldGateCheck(v))
        /\ WF_vars(ClaimHeld(v)) /\ WF_vars(HeldSend(v)) /\ WF_vars(HeldAccepted(v))
        /\ WF_vars(HeldRecordSent(v)) /\ WF_vars(HeldRelease(v))
        /\ WF_vars(ReadConfirmations(v)) /\ WF_vars(BeginPass(v)) /\ WF_vars(AdvanceRetry(v)) /\ WF_vars(PassDelivery(v))

\* SaveGroupSettings commits without consuming pending or held work.
Pause ==
    /\ ExercisePause /\ phase = "running"
    /\ phase' = "paused"
    /\ UNCHANGED vars

Resume ==
    /\ phase = "paused"
    /\ phase' = "resumed"
    /\ UNCHANGED vars

Next == Pause \/ Resume \/ (Work /\ UNCHANGED phase)

\* The owner may leave work paused indefinitely. Delivery is checked
\* on runs where the owner resumes. In-flight responses can finish.
state == <<phase, vars>>
Spec == Init /\ [][Next]_state /\ Fairness /\ WF_state(Resume)

NoPausedSend == [][phase = "paused" =>
    (\A v \in Servers :
        (hpc[v] # "await" => hpc'[v] # "await") /\
        (\A w \in Slots : wpc[w][v] # "await" => wpc'[w][v] # "await"))]_state

\* Sources, servers and dispatch slots are interchangeable in every action, so
\* the safety configs check one representative of each relabelling. TLC's
\* symmetry reduction is sound for invariants only; Liveness.cfg does not use it.
Symmetry == Permutations(Sources) \cup Permutations(Servers) \cup Permutations(Slots)

-----------------------------------------------------------------------------
(* Properties *)

TypeOK ==
    /\ pending \in [Sources -> Nat]
    /\ held \in [Servers -> Nat]
    /\ hgen \in [Servers -> Nat]
    /\ hretry \in [Servers -> BOOLEAN]
    /\ hstale \in [Servers -> BOOLEAN]
    /\ confirmation \in [Servers -> {"pending", "retry", "inactive"}]
    /\ ppc \in [Servers -> {"idle", "listed", "reading", "stale", "deliver"}]
    /\ passReads \in 0..MaxRetryPasses /\ invalidations \in 0..MaxInvalidations
    /\ avail \in [Servers -> BOOLEAN]
    /\ wstate \in [Slots -> {"free", "busy", "joined"}]
    /\ covered \in [Servers -> 0..MaxActivity]
    /\ acts \in 0..MaxActivity

\* A media server never loses a refresh it owes: while any activity has not
\* been covered by a refresh sent to that server, refresh_pending or that
\* server's refresh_held row still records it, so a restart cannot drop it.
NoLostRefresh ==
    \A v \in Servers : Owes(v) => (CurrentRows # {} \/ held[v] # None)

\* Two in-flight folder dispatches never carry the same observed revisions,
\* so a slow request cannot be duplicated by every scheduler wake-up.
NoDuplicateDispatch ==
    \A w1, w2 \in Slots :
        (w1 # w2 /\ wstate[w1] # "free" /\ wstate[w2] # "free") => wrows[w1] # wrows[w2]

\* Once every media server stays reachable, every covered refresh is delivered.
EventuallyDelivered ==
    (<>[](\A v \in Servers : avail[v])) => <>[](\A v \in Servers : ~Owes(v))

=============================================================================
