----------------------- MODULE MioLifecycle -----------------------
(***************************************************************************
 * A crash-safety model of mio's recovery-free running provider switch and
 * doctor/stop cleanup protocol in internal/app/activation.go, cleanup.go,
 * doctor.go and stop.go.
 *
 * Durable state modelled:
 *   rec     = state.json  (selection, deployment, instance)
 *   pending = pending.json (report-only interrupted evidence)
 *   gens    = known generation runtime paths on disk
 *
 * Live processes are represented by unique [pid, gen] tokens.  Every launch
 * records its generation path before launch.  A crash clears volatile command
 * state and leaves rec, pending, gens and live processes exactly as they were.
 * Doctor observes evidence without mutating.  Stop removes every discoverable
 * live owned process, clears pending evidence, clears the recorded instance
 * and prunes generations to the committed deployment.
 *
 * What is left out (see the verify-mio-lifecycle SKILL.md):
 *   - generation runtime validation, file allocation details, and file modes
 *   - health failure paths except FailureCleanup, DNS ownership, stop,
 *     start, stopped switch and selection resolution beyond the running switch
 *   - ambiguous/foreign process identity (model actions are verified owned)
 *   - automatic reconcile; mutations refuse on pending evidence instead
 ***************************************************************************)

EXTENDS Naturals, FiniteSets

CONSTANTS MaxGen, MaxPid

VARIABLES rec, pending, live, gens, nextGen, nextPid, cli

Providers == {"work", "travel"}

NoProc == [pid |-> 0, gen |-> 0]
Proc(pid, gen) == [pid |-> pid, gen |-> gen]

NoPending ==
  [present       |-> FALSE,
   operation     |-> "none",
   phase         |-> "none",
   previous      |-> 0,
   previousProv  |-> "none",
   previousSel   |-> "none",
   candidate     |-> 0,
   candidateProv |-> "none",
   intendedSel   |-> "none",
   instance      |-> NoProc]

NoCli ==
  [pc           |-> "idle",
   op           |-> "none",
   target       |-> "none",
   candGen      |-> 0,
   candidate    |-> NoProc,
   stoppedPrev  |-> FALSE]

SameInst(a, b) == a.pid = b.pid

\* A live owned process is discoverable when durable state or pending
\* evidence names it, or its immutable generation runtime path is known on
\* disk.  Doctor reports this evidence; stop can clean anything discoverable.
Discoverable(p) ==
  /\ p.pid /= 0
  /\ ( \/ p = rec.instance
       \/ (pending.present /\ p = pending.instance)
       \/ (p.gen \in gens))

vars == <<rec, pending, live, gens, nextGen, nextPid, cli>>

Init ==
  /\ rec = [selection  |-> "work",
            depGen     |-> 0,
            depProv    |-> "work",
            instance   |-> Proc(1, 0)]
  /\ pending = NoPending
  /\ live = {Proc(1, 0)}
  /\ gens = {0}
  /\ nextGen = 1
  /\ nextPid = 2
  /\ cli = NoCli

(***************************************************************************
 * Running provider switch: switch.go -> activate()
 ***************************************************************************)

SwitchStart ==
  /\ cli.pc = "idle"
  /\ ~pending.present
  /\ rec.instance \in live
  /\ \A p \in live : p = rec.instance
  /\ \E target \in Providers \ {rec.selection}:
       cli' = [NoCli EXCEPT !.pc = "prepare",
                            !.op = "switch",
                            !.target = target]
  /\ UNCHANGED <<rec, pending, live, gens, nextGen, nextPid>>

\* prepareCandidate allocates the immutable candidate generation before pending.
SwitchPrepare ==
  /\ cli.pc = "prepare"
  /\ nextGen <= MaxGen
  /\ cli' = [cli EXCEPT !.pc = "savePrepared",
                          !.candGen = nextGen]
  /\ gens' = gens \cup {nextGen}
  /\ nextGen' = nextGen + 1
  /\ UNCHANGED <<rec, pending, live, nextPid>>

\* activation.go: savePending(phase "prepared").
SwitchSavePrepared ==
  /\ cli.pc = "savePrepared"
  /\ pending' =
       [present       |-> TRUE,
        operation     |-> "switch",
        phase         |-> "prepared",
        previous      |-> rec.depGen,
        previousProv  |-> rec.depProv,
        previousSel   |-> rec.selection,
        candidate     |-> cli.candGen,
        candidateProv |-> cli.target,
        intendedSel   |-> cli.target,
        instance      |-> NoProc]
  /\ cli' = [cli EXCEPT !.pc = "saveReplacing"]
  /\ UNCHANGED <<rec, live, gens, nextGen, nextPid>>

\* activation.go: savePending(phase "replacing"), then Stop previous.
SwitchSaveReplacing ==
  /\ cli.pc = "saveReplacing"
  /\ pending' = [pending EXCEPT !.phase = "replacing"]
  /\ cli' = [cli EXCEPT !.pc = "stopPrevious"]
  /\ UNCHANGED <<rec, live, gens, nextGen, nextPid>>

StopPrevious ==
  /\ cli.pc = "stopPrevious"
  /\ rec.instance \in live
  /\ live' = live \ {rec.instance}
  /\ cli' = [cli EXCEPT !.pc = "saveLaunching",
                          !.stoppedPrev = TRUE]
  /\ UNCHANGED <<rec, pending, gens, nextGen, nextPid>>

\* activation.go: savePending(phase "launching"), then Process.Launch.
SwitchSaveLaunching ==
  /\ cli.pc = "saveLaunching"
  /\ pending' = [pending EXCEPT !.phase = "launching"]
  /\ cli' = [cli EXCEPT !.pc = "launchCandidate"]
  /\ UNCHANGED <<rec, live, gens, nextGen, nextPid>>

SwitchLaunchCandidate ==
  /\ cli.pc = "launchCandidate"
  /\ nextPid <= MaxPid
  /\ cli' = [cli EXCEPT !.pc = "saveActivating",
                          !.candidate = Proc(nextPid, cli.candGen)]
  /\ live' = live \cup {Proc(nextPid, cli.candGen)}
  /\ nextPid' = nextPid + 1
  /\ UNCHANGED <<rec, pending, gens, nextGen>>

\* activation.go: pending.Phase="activating"; pending.Instance=inst; savePending.
SwitchSaveActivating ==
  /\ cli.pc = "saveActivating"
  /\ pending' = [pending EXCEPT !.phase = "activating",
                              !.instance = cli.candidate]
  /\ cli' = [cli EXCEPT !.pc = "verifyCandidate"]
  /\ UNCHANGED <<rec, live, gens, nextGen, nextPid>>

\* All-success path: verifyCandidate succeeds.
SwitchVerify ==
  /\ cli.pc = "verifyCandidate"
  /\ cli' = [cli EXCEPT !.pc = "saveCommitting"]
  /\ UNCHANGED <<rec, pending, live, gens, nextGen, nextPid>>

\* activation.go: pending.Phase="committing"; savePending.
SwitchSaveCommitting ==
  /\ cli.pc = "saveCommitting"
  /\ pending' = [pending EXCEPT !.phase = "committing"]
  /\ cli' = [cli EXCEPT !.pc = "saveCommitState"]
  /\ UNCHANGED <<rec, live, gens, nextGen, nextPid>>

\* activation.go: buildCommittedRecord + saveState (selection, deployment and
\* instance are written together by one atomic replace of state.json).
SwitchSaveCommitState ==
  /\ cli.pc = "saveCommitState"
  /\ rec' = [rec EXCEPT !.selection = cli.target,
                        !.depGen    = cli.candGen,
                        !.depProv   = pending.candidateProv,
                        !.instance  = cli.candidate]
  /\ cli' = [cli EXCEPT !.pc = "clearCommitPending"]
  /\ UNCHANGED <<pending, live, gens, nextGen, nextPid>>

\* activation.go: clearPendingState.
SwitchClearPending ==
  /\ cli.pc = "clearCommitPending"
  /\ pending' = NoPending
  /\ cli' = NoCli
  /\ UNCHANGED <<rec, live, gens, nextGen, nextPid>>

\* Live failure cleanup: stop the launched candidate, clear pending evidence,
\* restore DNS (not modelled) and leave the previous deployment stopped.
\* Nothing relaunches the previous generation.
FailureCleanup ==
  /\ cli.pc \in {"saveActivating", "verifyCandidate", "saveCommitting", "saveCommitState"}
  /\ live' = live \ {cli.candidate}
  /\ pending' = NoPending
  /\ rec' = IF cli.stoppedPrev THEN [rec EXCEPT !.instance = NoProc] ELSE rec
  /\ cli' = NoCli
  /\ UNCHANGED <<gens, nextGen, nextPid>>

(***************************************************************************
 * Doctor is a read-only observer of Discoverable; no action mutates state.
 * Stop is the universal clean slate: it removes every discoverable live owned
 * process, clears pending evidence and recorded instance, and prunes
 * generations to the committed deployment.  Any undiscoverable live process
 * would survive, which the invariant detects.
 ***************************************************************************)

Stop ==
  /\ cli.pc = "idle"
  /\ live' = {p \in live : ~Discoverable(p)}
  /\ pending' = NoPending
  /\ rec' = [rec EXCEPT !.instance = NoProc]
  /\ gens' = IF rec.depGen /= 0 THEN {rec.depGen} ELSE {}
  /\ cli' = NoCli
  /\ UNCHANGED <<nextGen, nextPid>>

(***************************************************************************
 * Crash: mio dies; volatile command state is lost, durable files and live
 * child processes remain exactly as they are.
 ***************************************************************************)

Crash ==
  /\ cli.pc /= "idle"
  /\ cli' = NoCli
  /\ UNCHANGED <<rec, pending, live, gens, nextGen, nextPid>>

Next ==
  \/ SwitchStart
  \/ SwitchPrepare
  \/ SwitchSavePrepared
  \/ SwitchSaveReplacing
  \/ StopPrevious
  \/ SwitchSaveLaunching
  \/ SwitchLaunchCandidate
  \/ SwitchSaveActivating
  \/ SwitchVerify
  \/ SwitchSaveCommitting
  \/ SwitchSaveCommitState
  \/ SwitchClearPending
  \/ FailureCleanup
  \/ Stop
  \/ Crash

Spec == Init /\ [][Next]_vars

(***************************************************************************
 * Properties
 ***************************************************************************)

\* A pending switch must never change persisted selection except in the same
\* atomic state.json write that records the candidate deployment and identity.
PendingSelectionSafe ==
  (pending.present /\ pending.operation = "switch") =>
    ( \/ rec.selection = pending.previousSel
       \/ ( rec.selection = pending.intendedSel
            /\ rec.depGen = pending.candidate
            /\ rec.depProv = pending.candidateProv
            /\ rec.instance.pid /= 0
            /\ SameInst(rec.instance, pending.instance)))

\* After a command stops, fails cleanup or crashes, every live owned mihomo
\* process is discoverable from state.json, pending evidence or a known
\* generation runtime path.  With no pending evidence, a recorded instance is
\* live exactly when one is live.
ProcessDiscoverability ==
  cli.pc = "idle" =>
    ( /\ \A p \in live : Discoverable(p)
      /\ (~pending.present => (rec.instance.pid = 0 \/ rec.instance \in live)))

=============================================================================
