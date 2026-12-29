------------------------------- MODULE Albums -------------------------------
EXTENDS Naturals

\* One Lidarr connection, one folder and one media server. Destinations and
\* RefreshQueue treat a queue row as one obligation. This module opens that row
\* and checks which albums it owes, across pauses, in-flight answers and a
\* connection that moves to another installation.
Names == {"a", "b"}
None == {}
VARIABLES paused, gen, imports, present, pending, held, flight,
          owed, paid, gap, pauses, restarted

vars == <<paused, gen, imports, present, pending, held, flight,
          owed, paid, gap, pauses, restarted>>

\* A debt names the installation, the album and the import that created it.
\* destination_albums and music_albums store the event key and that revision.
Init ==
    /\ paused = FALSE /\ gen = 1 /\ imports = 0 /\ present = {}
    /\ pending = {} /\ held = {} /\ flight = None
    /\ owed = {} /\ paid = {} /\ gap = 0 /\ pauses = 0 /\ restarted = FALSE

Same(d, e) == d[1] = e[1] /\ d[2] = e[2]
Merge(old, new) == {d \in old : \A e \in new : ~Same(d, e)} \cup new

\* pendingDestinations adds an eligible album to the unpaid ones and carries
\* them unchanged when the server is paused. owed is the promise, kept apart
\* from the rows. An album waiting in a hold stays owed there as well.
Import(n) ==
    /\ imports < 3
    /\ imports' = imports + 1
    /\ present' = present \cup {<<gen, n>>}
    /\ LET new == {<<gen, n, imports'>>} IN
       IF paused THEN UNCHANGED <<pending, owed>>
       ELSE /\ pending' = Merge(pending, new)
            /\ owed' = (owed \ {d \in pending \ held : \E e \in new : Same(d, e)}) \cup new
    /\ UNCHANGED <<paused, gen, held, flight, paid, gap, pauses, restarted>>

Remove(n) ==
    /\ <<gen, n>> \in present
    /\ present' = present \ {<<gen, n>>}
    /\ UNCHANGED <<paused, gen, imports, pending, held, flight, owed, paid, gap, pauses, restarted>>

Pause ==
    /\ ~paused /\ pauses < 2
    /\ paused' = TRUE /\ pauses' = pauses + 1
    /\ UNCHANGED <<gen, imports, present, pending, held, flight, owed, paid, gap, restarted>>

\* Imports up to this point need a recheck. Later ones do not.
Resume ==
    /\ paused /\ paused' = FALSE /\ gap' = imports
    /\ UNCHANGED <<gen, imports, present, pending, held, flight, owed, paid, pauses, restarted>>

\* resetReplacedArr deletes the connection's pending rows. A hold belongs to
\* the media server and stays.
Replace ==
    /\ gen = 1 /\ gen' = 2
    /\ pending' = {}
    /\ owed' = owed \ (pending \ held)
    /\ UNCHANGED <<paused, imports, present, held, flight, paid, gap, pauses, restarted>>

\* OwedAlbums cannot verify an album of an earlier installation, so it stays due.
Verifiable(d) == d[1] = gen
Gone(d) == Verifiable(d) /\ d[3] <= gap /\ <<d[1], d[2]>> \notin present
Work == IF pending # {} THEN pending ELSE held

\* A pending dispatch also covers an older hold on the same server.
Start ==
    /\ ~paused /\ flight = None /\ Work # {}
    /\ \E d \in Work : ~Gone(d)
    /\ flight' = pending \cup held
    /\ UNCHANGED <<paused, gen, imports, present, pending, held, owed, paid, gap, pauses, restarted>>

\* A paused server, an outage or an unavailable album lookup moves the row.
Hold ==
    /\ flight = None /\ pending # {}
    /\ held' = Merge(held, pending) /\ pending' = {}
    /\ owed' = (owed \ {d \in held : \E e \in pending : Same(d, e)}) \cup pending
    /\ UNCHANGED <<paused, gen, imports, present, flight, paid, gap, pauses, restarted>>

\* Every owed album is confirmed gone, so the row retires without a send.
Retire ==
    /\ ~paused /\ flight = None /\ Work # {}
    /\ \A d \in Work : Gone(d)
    /\ pending' = {}
    /\ held' = IF pending # {} THEN held ELSE {}
    /\ owed' = owed \ {d \in Work \ (pending' \cup held') : d[1] = gen /\ <<d[1], d[2]>> \notin present}
    /\ UNCHANGED <<paused, gen, imports, present, flight, paid, gap, pauses, restarted>>

\* RecordRefreshSent saves a receipt for an unchanged row. creditAlbums drops
\* the covered albums when a newer import replaced it during the request.
Accept ==
    /\ flight # None
    /\ pending' = pending \ flight
    /\ held' = held \ flight
    /\ paid' = paid \cup {d[3] : d \in flight}
    /\ owed' = owed \ flight
    /\ flight' = None
    /\ UNCHANGED <<paused, gen, imports, present, gap, pauses, restarted>>

\* A transient failure or a restart loses the answer and keeps the rows.
Fail ==
    /\ flight # None /\ ~restarted /\ restarted' = TRUE
    /\ flight' = None
    /\ UNCHANGED <<paused, gen, imports, present, pending, held, owed, paid, gap, pauses>>

Next == (\E n \in Names : Import(n) \/ Remove(n)) \/ Pause \/ Resume \/ Replace
        \/ Start \/ Hold \/ Retire \/ Accept \/ Fail
Spec == Init /\ [][Next]_vars

NoLostAlbum == owed \subseteq pending \cup held
NoPaidAlbum == \A d \in pending \cup held : d[3] \notin paid
NoRevivedAlbum == \A d \in pending : d[1] = gen
=============================================================================
