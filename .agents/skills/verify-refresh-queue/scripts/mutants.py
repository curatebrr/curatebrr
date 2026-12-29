#!/usr/bin/env python3
"""Show that each property can still fail.

Each mutant applies one plausible code break to a copy of the model and runs
TLC on it. A mutant passes when TLC reports the property it targets. Run with
`python3 -I scripts/mutants.py` from the skill directory or anywhere else.
"""
import pathlib, shutil, subprocess, sys, tempfile

HERE = pathlib.Path(__file__).resolve().parent.parent
MODEL = HERE / "model"
CHECK = HERE / "scripts" / "check.sh"

# name, config, property TLC must report, code break, model text, replacement
MUTANTS = [
    ("newest-album-only", "Albums", "NoLostAlbum",
     "a new import forgets the unpaid albums already queued for the folder",
     r"/\ pending' = Merge(pending, new)", r"/\ pending' = new"),
    ("replacement-answers-for-old-album", "Albums", "NoLostAlbum",
     "a replacement Lidarr is asked about the earlier installation's album",
     "Verifiable(d) == d[1] = gen", "Verifiable(d) == TRUE"),
    ("replacement-drops-hold", "Albums", "NoLostAlbum",
     "replacing Lidarr discards work a media server already holds",
     "/\\ UNCHANGED <<paused, imports, present, held, flight, paid, gap, pauses, restarted>>",
     "/\\ held' = {} /\\ UNCHANGED <<paused, imports, present, flight, paid, gap, pauses, restarted>>"),
    ("replacement-revives-pending", "Albums", "NoRevivedAlbum",
     "replacing Lidarr keeps pending work from the earlier installation",
     "/\\ gen = 1 /\\ gen' = 2\n    /\\ pending' = {}", "/\\ gen = 1 /\\ gen' = 2\n    /\\ pending' = pending"),
    ("keep-paid-album", "Albums", "NoPaidAlbum",
     "an import during a request keeps the albums its answer covered",
     r"pending' = pending \ flight", r"pending' = IF pending \subseteq flight THEN {} ELSE pending"),
    ("rehold-after-fallback", "Destinations", "KeepReceipt",
     "a deferred rename fallback erases the accepted old folder receipt",
     "delivered' = delivered", "delivered' = IF defer THEN [delivered EXCEPT ![\"A\"] = 0] ELSE delivered"),
    ("lose-carried-answer", "Destinations", "CreditAnswer",
     "a paused import replaces the queue row while its original answer is in flight",
     "![v] = flight[v]", r"![v] = IF v \in retained THEN @ ELSE flight[v]"),
    ("overwrite-paused-destination", "Destinations", "NoLostRefresh",
     "a later import discards a paused destination's earlier work",
     r"retained' = {s \in Pending \ eligible : delivered[s] # current[s]}", "retained' = {}"),
    ("retain-delivered-on-requeue", "Destinations", "RetainOnlyOwed",
     "revive a recorded refresh when a paused import replaces pending work",
     r"retained' = {s \in Pending \ eligible : delivered[s] # current[s]}", r"retained' = Pending \ eligible"),
    ("overwrite-pause-snapshot", "Destinations", "OnlyOwed",
     "replace an earlier frozen target on a second pause",
     "IF @ # 0 THEN @ ELSE IF", "IF"),
    ("send-replaced-target", "Destinations", "OnlyOwed",
     "skip the current file check on resume",
     r"snapshot[v] = 0 \/ current[v] = snapshot[v]", "TRUE"),
    ("forget-paused-receipt", "Destinations", "OnlyOwed",
     "dispatch an earlier revision again after its receipt",
     "delivered[v] # current[v]", "TRUE"),
    ("forget-receipt-on-restart", "Destinations", "OnlyOwed",
     "lose the exact destination receipt when a sibling leaves the folder pending",
     "delivered[v] # current[v]", r"(restarted \/ delivered[v] # current[v])"),
    ("receipt-cancels-retry", "Destinations", "RetryHeld",
     "treat the original receipt as covering a held retry after pause",
     r"delivered[v] # current[v] \/ RetryDue(v)", r"delivered[v] # current[v] \/ (RetryDue(v) /\ snapshot[v] = 0)"),
    ("send-resolved-retry", "Destinations", "OnlyOwed",
     "send a held retry after its only catalog difference resolves",
     r"delivered[v] # current[v] \/ RetryDue(v)", r'delivered[v] # current[v] \/ RetryDue(v) \/ (v = "A" /\ retry[1] = "resolved")'),
    ("resolved-retry-cancels-sibling", "Destinations", "RetryHeld",
     "skip an independent reserved attempt after a sibling resolves",
     r"delivered[v] # current[v] \/ RetryDue(v)", r'delivered[v] # current[v] \/ (RetryDue(v) /\ retry[1] # "resolved")'),
    ("catalog-cancels-ordinary", "Destinations", "CatalogOnly",
     "apply a catalog update to a retry proven by a pass",
     r'retry[k] = "catalog" /\ "A" \in Active', r'retry[k] \in Open /\ "A" \in Active'),
    ("paused-folder-sent", "Pause", "NoPausedSend",
     "refreshServer starts another request after a pause",
     'IF phase = "paused" THEN "failhold" ELSE "await"', '"await"'),
    ("paused-held-sent", "Pause", "NoPausedSend",
     "refreshHeld sends a claimed delivery after a pause",
     'IF phase = "paused" THEN "finish" ELSE "await"', '"await"'),
    ("paused-folder-dropped", "Pause", "NoLostRefresh",
     "paused server forgets the unsent delivery",
     'IF phase = "paused" THEN "failhold" ELSE "await"',
     'IF phase = "paused" THEN "done" ELSE "await"'),
    ("complete-ignores-connection-fence", "Safety", "NoLostRefresh",
     "CompleteRefresh consumes pending rows after an old-credential rejection",
     "/\\ IF \\A v \\in Servers : ~wstale[w][v]",
     "/\\ IF TRUE"),
    ("held-complete-ignores-connection-fence", "Safety", "NoLostRefresh",
     "CompleteHeldRefresh consumes held work after an old-credential rejection",
     "/\\ IF ~hstale[v] /\\ held[v] = hrev[v]",
     "/\\ IF held[v] = hrev[v]"),
    ("retry-merge-overwrites-ordinary", "Safety", "NoLostRefresh",
     "AdvanceConfirmation marks an existing ordinary hold as retry-only",
     "(held[v] = None \\/ hretry[v])",
     "TRUE"),
    ("complete-whole-folder", "Safety", "NoLostRefresh",
     "store.CompleteRefresh deletes the folder's rows without matching revision",
     "IF <<s, pending[s]>> \\in wrows[w] THEN None ELSE pending[s]]",
     "None]"),
    ("retry-sent-ignores-revision", "Safety", "NoLostRefresh",
     "store.RecordRetrySent deletes the held row without matching revision",
     "/\\ IF wheld[w][v] # None /\\ held[v] = wheld[w][v]",
     "/\\ IF wheld[w][v] # None"),
    ("transient-failure-not-held", "Safety", "NoLostRefresh",
     "refreshServer stops calling HoldPendingRefresh after a transient failure",
     'wpc[w][v] = "failhold"\n    /\\ HoldIfObserved(v, wrows[w])',
     'wpc[w][v] = "failhold"\n    /\\ UNCHANGED <<held, hgen, hretry>>'),
    ("no-covered-check", "Safety", "NoDuplicateDispatch",
     "schedule no longer skips groups whose revisions are all in flight",
     "/\\ ~Covered(CurrentRows)",
     "/\\ TRUE"),
    ("held-skipped-when-quiet", "Liveness", "EventuallyDelivered",
     "schedule's held loop skips folders without pending rows instead of with them",
     '/\\ hpc[v] = "idle" /\\ held[v] # None /\\ CurrentRows = {}',
     '/\\ hpc[v] = "idle" /\\ held[v] # None /\\ CurrentRows # {}'),
]

def main() -> int:
    only = set(sys.argv[1:])
    failed = 0
    for name, config, prop, code_break, old, new in MUTANTS:
        if only and name not in only:
            continue
        module = f"{config}.tla" if config in ("Albums", "Destinations") else "RefreshQueue.tla"
        source = (MODEL / module).read_text()
        if source.count(old) != 1:
            print(f"MUTANT {name}: its model text is gone; update it to the current model")
            failed += 1
            continue
        work = pathlib.Path(tempfile.mkdtemp(prefix=f"refresh-queue-{name}-"))
        for cfg in MODEL.glob("*.cfg"):
            shutil.copy(cfg, work)
        (work / module).write_text(source.replace(old, new))
        run = subprocess.run(["bash", str(CHECK), "--model", str(work), config],
                             capture_output=True, text=True)
        text = run.stdout + run.stderr
        temporal = prop == "EventuallyDelivered" and "Temporal properties were violated" in text
        action = prop in ("NoPausedSend", "CatalogOnly", "RetainOnlyOwed", "KeepReceipt", "CreditAnswer") and f"Action property {prop} is violated" in text
        if run.returncode != 0 and (f"Invariant {prop} is violated" in text or temporal or action):
            print(f"MUTANT {name}: caught by {prop} ({code_break})")
            shutil.rmtree(work)
        else:
            print(f"MUTANT {name}: NOT caught, expected {prop}. Work dir {work}\n{text}")
            failed += 1
    return 1 if failed else 0

if __name__ == "__main__":
    sys.exit(main())
