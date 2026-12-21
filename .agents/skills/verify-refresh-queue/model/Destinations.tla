--------------------------- MODULE Destinations ---------------------------
EXTENDS Naturals, FiniteSets

\* Project one coalesced source/folder onto two destinations. A can pause,
\* B stays active. RefreshQueue checks the worker and transaction fences.
Servers == {"A","B"}
VARIABLES phase, imports, latest, retained, held, snapshot, delivered,
          current, required, flight, restarted

vars == <<phase, imports, latest, retained, held, snapshot, delivered,
          current, required, flight, restarted>>
Empty == [v \in Servers |-> 0]
Init ==
    /\ phase = "running" /\ imports = 0 /\ latest = {} /\ retained = {}
    /\ held = {} /\ snapshot = Empty /\ delivered = Empty
    /\ current = Empty /\ required = Empty /\ flight = Empty /\ restarted = FALSE

Pending == latest \cup retained
Active == IF phase = "paused" THEN {"B"} ELSE Servers

\* savePauses captures only work still pending or held. The snapshot also
\* keeps the target revision to recognize receipts from outstanding calls.
Pause ==
    /\ phase = "running" /\ phase' = "paused"
    /\ snapshot' = [snapshot EXCEPT !["A"] =
        IF "A" \in Pending \cup held THEN current["A"] ELSE 0]
    /\ UNCHANGED <<imports,latest,retained,held,delivered,current,required,flight,restarted>>

Resume ==
    /\ phase = "paused" /\ phase' = "resumed"
    /\ UNCHANGED <<imports,latest,retained,held,snapshot,delivered,current,required,flight,restarted>>

\* queueFolder replaces the timer. retainedServers keeps the earlier
\* obligation for a destination omitted by this import. After resume a
\* history event can still belong to the gap. An eligible import always
\* replaces that destination's old target with its own fresh revision.
Import(eligible, replaced) ==
    /\ imports < 3
    /\ eligible = Active \/ (phase = "resumed" /\ eligible = {"B"})
    /\ replaced => "A" \notin eligible /\ flight["A"] = 0 /\ snapshot["A"] # 0
    /\ imports' = imports + 1
    /\ latest' = eligible
    /\ retained' = Pending \ eligible
    /\ snapshot' = [v \in Servers |-> IF v \in eligible THEN 0 ELSE snapshot[v]]
    /\ current' = [v \in Servers |-> IF v \in eligible \/ replaced THEN imports' ELSE current[v]]
    /\ required' = [v \in Servers |-> IF v \in eligible THEN imports'
                                     ELSE IF replaced THEN 0 ELSE required[v]]
    /\ UNCHANGED <<phase,held,delivered,flight,restarted>>

\* One destination's pending or held worker, after the delivery lock.
\* RefreshStillDue rejects a file that another import replaced.
Due(v) == /\ v \in (Pending \cup held) \cap Active
          /\ flight[v] = 0
          /\ snapshot[v] = 0 \/ current[v] = snapshot[v]
          /\ delivered[v] # current[v]

Start(v) ==
    /\ Due(v)
    /\ flight' = [flight EXCEPT ![v] = current[v]]
    /\ UNCHANGED <<phase,imports,latest,retained,held,snapshot,delivered,current,required,restarted>>

\* RecordRefreshSent credits the actual revision even across a pause.
Accept(v) ==
    /\ flight[v] # 0
    /\ delivered' = [delivered EXCEPT ![v] = flight[v]]
    /\ flight' = [flight EXCEPT ![v] = 0]
    /\ UNCHANGED <<phase,imports,latest,retained,held,snapshot,current,required,restarted>>

\* After the workers return: HoldPendingRefresh for paused destinations
\* and conditional completion of this vector. No extra imports interleave
\* inside this projection. RefreshQueue checks those interleavings.
Complete ==
    /\ Pending \cup held # {} /\ flight = Empty
    /\ \A v \in Servers : ~Due(v)
    /\ held' = (held \cup Pending) \ Active
    /\ latest' = {} /\ retained' = {}
    /\ UNCHANGED <<phase,imports,snapshot,delivered,current,required,flight,restarted>>

Restart ==
    /\ ~restarted /\ restarted' = TRUE /\ flight' = Empty
    /\ UNCHANGED <<phase,imports,latest,retained,held,snapshot,delivered,current,required>>

Next == Pause \/ Resume \/ Complete \/ Restart
        \/ (\E e \in SUBSET Servers, r \in BOOLEAN : Import(e,r))
        \/ (\E v \in Servers : Start(v) \/ Accept(v))
Spec == Init /\ [][Next]_vars /\ WF_vars(Resume) /\ WF_vars(Complete)
        /\ (\A v \in Servers : WF_vars(Start(v)) /\ WF_vars(Accept(v)))

NoLostRefresh == \A v \in Servers :
    required[v] > delivered[v] => v \in (Pending \cup held)
OnlyOwed == \A v \in Servers : Due(v) => required[v] > delivered[v]
EventuallyDelivered == <>[](\A v \in Servers : required[v] <= delivered[v])
=============================================================================
