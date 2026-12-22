--------------------------- MODULE Destinations ---------------------------
EXTENDS Naturals, FiniteSets

\* Project one coalesced source/folder onto two destinations. A can pause,
\* B stays active. RefreshQueue checks the worker and transaction fences.
Servers == {"A","B"}
Attempts == {1,2}
Open == {"ordinary", "catalog"}
VARIABLES phase, imports, latest, retained, held, snapshot, delivered,
          current, required, flight, restarted, retry

vars == <<phase, imports, latest, retained, held, snapshot, delivered,
          current, required, flight, restarted, retry>>
Empty == [v \in Servers |-> 0]
Init ==
    /\ phase = "running" /\ imports = 0 /\ latest = {} /\ retained = {}
    /\ held = {} /\ snapshot = Empty /\ delivered = Empty
    /\ current = Empty /\ required = Empty /\ flight = Empty /\ restarted = FALSE /\ retry = [k \in Attempts |-> "unused"]

Pending == latest \cup retained
Paused == phase \in {"paused", "pausedAgain"}
Resumed == phase \in {"resumed", "resumedAgain"}
Active == IF Paused THEN {"B"} ELSE Servers

\* savePauses captures only work still pending or held. The snapshot also
\* keeps the target revision to recognize receipts from outstanding calls.
\* ON CONFLICT DO NOTHING preserves an earlier snapshot on a second pause.
Pause ==
    /\ phase \in {"running", "resumed"}
    /\ phase' = IF phase = "running" THEN "paused" ELSE "pausedAgain"
    /\ snapshot' = [snapshot EXCEPT !["A"] =
        IF @ # 0 THEN @ ELSE IF "A" \in Pending \cup held THEN current["A"] ELSE 0]
    /\ UNCHANGED <<imports,latest,retained,held,delivered,current,required,flight,restarted,retry>>

Resume ==
    /\ Paused
    /\ phase' = IF phase = "paused" THEN "resumed" ELSE "resumedAgain"
    /\ UNCHANGED <<imports,latest,retained,held,snapshot,delivered,current,required,flight,restarted,retry>>

\* Commit order distinguishes imports on either side of a pause or resume
\* even with equal timestamps. The destination_revisions entries
\* persist this decision for known destinations across a second pause.
\* queueFolder replaces the timer. pendingDestinations keeps the earlier
\* unpaid obligation for a destination omitted by this import. After resume a
\* history event can still belong to the gap. An eligible import always
\* replaces that destination's old target with its own fresh revision.
Import(eligible, replaced) ==
    /\ imports < 3
    /\ eligible = Active \/ (Resumed /\ eligible = {"B"})
    /\ replaced => "A" \notin eligible /\ flight["A"] = 0 /\ snapshot["A"] # 0
    /\ imports' = imports + 1
    /\ latest' = eligible
    /\ retained' = {s \in Pending \ eligible : delivered[s] # current[s]}
    /\ snapshot' = [v \in Servers |-> IF v \in eligible THEN 0 ELSE snapshot[v]]
    /\ current' = [v \in Servers |-> IF v \in eligible \/ replaced THEN imports' ELSE current[v]]
    /\ required' = [v \in Servers |-> IF v \in eligible THEN imports'
                                     ELSE IF replaced THEN 0 ELSE required[v]]
    /\ retry' = [k \in Attempts |-> IF retry[k] \in Open /\ ("A" \in eligible \/ replaced)
                                    THEN "done" ELSE retry[k]]
    /\ UNCHANGED <<phase,held,delivered,flight,restarted>>

\* AdvanceConfirmation or ResetMismatch reserves an independent attempt
\* per title. Two titles can share A's hold and one folder delivery.
RetryDue(v) == v = "A" /\ (\E k \in Attempts : retry[k] \in Open)
ReserveRetry(k) ==
    /\ retry[k] = "unused" /\ "A" \in Active /\ "A" \notin Pending
    /\ "A" \notin held \/ RetryDue("A")
    /\ flight["A"] = 0 /\ delivered["A"] = current["A"] /\ required["A"] > 0
    /\ \E kind \in Open : retry' = [retry EXCEPT ![k] = kind]
    /\ held' = held \cup {"A"}
    /\ UNCHANGED <<phase,imports,latest,retained,snapshot,delivered,current,required,flight,restarted>>

\* recheck / catalogMismatch reads current eligibility before a send.
\* "resolved" projects that input, not a new persisted queue state.
\* The old receipt is unchanged. Complete can retire the hold only if
\* no sibling still needs delivery on the same target revision.
CatalogResolved(k) ==
    /\ retry[k] = "catalog" /\ "A" \in Active /\ flight["A"] = 0
    /\ retry' = [retry EXCEPT ![k] = "resolved"]
    /\ UNCHANGED <<phase,imports,latest,retained,held,snapshot,delivered,current,required,flight,restarted>>

\* One destination's pending or held worker, after the delivery lock.
\* RefreshStillDue rejects a file that another import replaced.
Due(v) == /\ v \in (Pending \cup held) \cap Active
          /\ flight[v] = 0
          /\ snapshot[v] = 0 \/ current[v] = snapshot[v]
          /\ delivered[v] # current[v] \/ RetryDue(v)

Start(v) ==
    /\ Due(v)
    /\ flight' = [flight EXCEPT ![v] = current[v]]
    /\ UNCHANGED <<phase,imports,latest,retained,held,snapshot,delivered,current,required,restarted,retry>>

\* RecordRefreshSent credits the actual revision even across a pause.
Accept(v) ==
    /\ flight[v] # 0
    /\ delivered' = [delivered EXCEPT ![v] = flight[v]]
    /\ flight' = [flight EXCEPT ![v] = 0]
    /\ retry' = [k \in Attempts |-> IF v = "A" /\ retry[k] \in Open THEN "done" ELSE retry[k]]
    /\ UNCHANGED <<phase,imports,latest,retained,held,snapshot,current,required,restarted>>

\* After the workers return: HoldPendingRefresh for paused destinations
\* and conditional completion of this vector. No extra imports interleave
\* inside this projection. RefreshQueue checks those interleavings.
\* A deferred rename fallback leaves the new folder owed on the existing
\* hold. The old-folder receipt survives both this step and restart.
Complete(defer) ==
    /\ defer => /\ "A" \in held \cap Active
                  /\ delivered["A"] = current["A"] /\ current["A"] > 0
    /\ delivered' = delivered
    /\ Pending \cup held # {} /\ flight = Empty
    /\ \A v \in Servers : ~Due(v)
    /\ held' = ((held \cup Pending) \ Active) \cup (IF defer THEN {"A"} ELSE {})
    /\ latest' = {} /\ retained' = {}
    /\ UNCHANGED <<phase,imports,snapshot,current,required,flight,restarted,retry>>

Restart ==
    /\ ~restarted /\ restarted' = TRUE /\ flight' = Empty
    /\ UNCHANGED <<phase,imports,latest,retained,held,snapshot,delivered,current,required,retry>>

Next == (\E k \in Attempts : ReserveRetry(k) \/ CatalogResolved(k))
        \/ Pause \/ Resume \/ Complete(FALSE) \/ Complete(TRUE) \/ Restart
        \/ (\E e \in SUBSET Servers, r \in BOOLEAN : Import(e,r))
        \/ (\E v \in Servers : Start(v) \/ Accept(v))
Spec == Init /\ [][Next]_vars /\ WF_vars(Resume) /\ WF_vars(Complete(FALSE))
        /\ (\A v \in Servers : WF_vars(Start(v)) /\ WF_vars(Accept(v)))

NoLostRefresh == \A v \in Servers :
    required[v] > delivered[v] => v \in (Pending \cup held)
\* Check before queueFolder replaces the row and removes its receipts.
\* An answer accepted after replacement is a separate interleaving.
RetainOnlyOwed == [][imports' > imports =>
    \A s \in retained' : delivered[s] < current[s]]_vars
\* Every committed answer earns its observed revision, even when a
\* paused import changed the shared row while the response was in flight.
CreditAnswer == [][\A v \in Servers :
    flight[v] # 0 /\ flight'[v] = 0 /\ restarted' = restarted =>
        delivered'[v] = flight[v]]_vars
KeepReceipt == [][\A v \in Servers : delivered'[v] >= delivered[v]]_vars
RetryHeld == RetryDue("A") => "A" \in held
OnlyOwed == \A v \in Servers : Due(v) => required[v] > delivered[v] \/ RetryDue(v)
\* Only a reservation whose sole evidence is the catalog can resolve
\* without a send or a superseding target. Check its kind before the step.
CatalogOnly == [][\A k \in Attempts :
    retry'[k] = "resolved" /\ retry[k] # "resolved" => retry[k] = "catalog"]_vars
EventuallyDelivered == <>[](~RetryDue("A") /\ (\A v \in Servers : required[v] <= delivered[v]))
=============================================================================
