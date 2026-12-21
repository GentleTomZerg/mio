----------------------- MODULE MioLifecycle -----------------------
(***************************************************************************
 * A crash-safety model of mio's running provider switch and the recovery
 * procedure in internal/app/activation.go and internal/app/recover.go.
 *
 * Durable state modelled:
 *   rec     = state.json  (selection, deployment, instance)
 *   pending = pending.json (present/phase/previous/candidate/instance)
 *
 * Live processes are represented by unique [pid, gen] tokens.  A crash is
 * an action that clears the volatile command state (cli) at any point,
 * leaving rec, pending and live processes exactly as they were on disk or on
 * the host.  Recovery is modelled as a separate command so a crash can also
 * interrupt recovery itself.
 *
 * What is left out (see the verify-mio-lifecycle SKILL.md):
 *   - generation directory allocation, validation, pruning, and file modes
 *   - health/verify failures, stop/launch failures, and ambiguous process
 *     probes; modelled actions are the all-succeed path
 *   - DNS ownership, stop, start, stopped switch, and managed DNS records
 *   - automatic reconcile at the start of a later mutation; the model calls
 *     Recover explicitly, which runs the same recoverPending function
 *   - external process exits other than those performed by Stop
 ***************************************************************************)

EXTENDS Naturals, FiniteSets

CONSTANTS MaxGen, MaxPid

VARIABLES rec, pending, live, nextGen, nextPid, cli

Providers == {"work", "travel"}

NoProc == [pid |-> 0, gen |-> 0]
Proc(pid, gen) == [pid |-> pid, gen |-> gen]

NoPending ==
  [present       |-> FALSE,
   operation     |-> "none",
   phase         |-> "none",
   wasRunning    |-> FALSE,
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
   previousProc |-> NoProc]

SameInst(a, b) == a.pid = b.pid

PendingLaunchPhase ==
  pending.phase \in {"launching", "activating", "committing"}

CandidateMatches ==
  {p \in live : p.gen = pending.candidate}

\* pendingCommitted in internal/app/recover.go, specialised to a running switch.
PendingCommitted ==
  /\ pending.present
  /\ pending.operation = "switch"
  /\ rec.depGen = pending.candidate
  /\ rec.depProv = pending.candidateProv
  /\ rec.selection = pending.intendedSel
  /\ (pending.instance.pid = 0 \/ SameInst(rec.instance, pending.instance))

\* A live owned process is accounted for when durable state or pending evidence
\* lets mio identify it: state.instance, pending.instance, or the candidate
\* runtime path that ProcessLocator.Locate searches for an interrupted launch.
Accounted(p) ==
  \/ p = rec.instance
  \/ (pending.present /\
       ( \/ (pending.instance.pid /= 0 /\ p = pending.instance)
          \/ (pending.instance.pid = 0
              /\ pending.operation = "switch"
              /\ pending.wasRunning
              /\ PendingLaunchPhase
              /\ p.gen = pending.candidate)))

 vars == <<rec, pending, live, nextGen, nextPid, cli>>

Init ==
  /\ rec = [selection  |-> "work",
            depGen     |-> 0,
            depProv    |-> "work",
            instance   |-> Proc(1, 0)]
  /\ pending = NoPending
  /\ live = {Proc(1, 0)}
  /\ nextGen = 1
  /\ nextPid = 2
  /\ cli = NoCli

(***************************************************************************
 * Running provider switch: internal/app/switch.go -> activate()
 ***************************************************************************)

SwitchStart ==
  /\ cli.pc = "idle"
  /\ ~pending.present
  /\ rec.instance \in live
  /\ \E target \in Providers \ {rec.selection}:
       cli' = [NoCli EXCEPT !.pc = "prepare",
                            !.op = "switch",
                            !.target = target]
  /\ UNCHANGED <<rec, pending, live, nextGen, nextPid>>

\* prepareCandidate allocates the candidate generation before pending.json.
SwitchPrepare ==
  /\ cli.pc = "prepare"
  /\ nextGen <= MaxGen
  /\ cli' = [cli EXCEPT !.pc = "savePrepared",
                          !.candGen = nextGen]
  /\ nextGen' = nextGen + 1
  /\ UNCHANGED <<rec, pending, live, nextPid>>

\* activation.go: savePending(phase "prepared").
SwitchSavePrepared ==
  /\ cli.pc = "savePrepared"
  /\ pending' =
       [present       |-> TRUE,
        operation     |-> "switch",
        phase         |-> "prepared",
        wasRunning    |-> TRUE,
        previous      |-> rec.depGen,
        previousProv  |-> rec.depProv,
        previousSel   |-> rec.selection,
        candidate     |-> cli.candGen,
        candidateProv |-> cli.target,
        intendedSel   |-> cli.target,
        instance      |-> NoProc]
  /\ cli' = [cli EXCEPT !.pc = "saveReplacing"]
  /\ UNCHANGED <<rec, live, nextGen, nextPid>>

\* activation.go: savePending(phase "replacing"), then Stop previous.
SwitchSaveReplacing ==
  /\ cli.pc = "saveReplacing"
  /\ pending' = [pending EXCEPT !.phase = "replacing"]
  /\ cli' = [cli EXCEPT !.pc = "stopPrevious"]
  /\ UNCHANGED <<rec, live, nextGen, nextPid>>

StopPrevious ==
  /\ cli.pc = "stopPrevious"
  /\ rec.instance \in live
  /\ live' = live \ {rec.instance}
  /\ cli' = [cli EXCEPT !.pc = "saveLaunching"]
  /\ UNCHANGED <<rec, pending, nextGen, nextPid>>

\* activation.go: savePending(phase "launching"), then Process.Launch.
SwitchSaveLaunching ==
  /\ cli.pc = "saveLaunching"
  /\ pending' = [pending EXCEPT !.phase = "launching"]
  /\ cli' = [cli EXCEPT !.pc = "launchCandidate"]
  /\ UNCHANGED <<rec, live, nextGen, nextPid>>

SwitchLaunchCandidate ==
  /\ cli.pc = "launchCandidate"
  /\ nextPid <= MaxPid
  /\ cli' = [cli EXCEPT !.pc = "saveActivating",
                          !.candidate = Proc(nextPid, cli.candGen)]
  /\ live' = live \cup {Proc(nextPid, cli.candGen)}
  /\ nextPid' = nextPid + 1
  /\ UNCHANGED <<rec, pending, nextGen>>

\* activation.go: pending.Phase="activating"; pending.Instance=inst; savePending.
SwitchSaveActivating ==
  /\ cli.pc = "saveActivating"
  /\ pending' = [pending EXCEPT !.phase = "activating",
                              !.instance = cli.candidate]
  /\ cli' = [cli EXCEPT !.pc = "verifyCandidate"]
  /\ UNCHANGED <<rec, live, nextGen, nextPid>>

\* All-success path: verifyCandidate succeeds.
SwitchVerify ==
  /\ cli.pc = "verifyCandidate"
  /\ cli' = [cli EXCEPT !.pc = "saveCommitting"]
  /\ UNCHANGED <<rec, pending, live, nextGen, nextPid>>

\* activation.go: pending.Phase="committing"; savePending.
SwitchSaveCommitting ==
  /\ cli.pc = "saveCommitting"
  /\ pending' = [pending EXCEPT !.phase = "committing"]
  /\ cli' = [cli EXCEPT !.pc = "saveCommitState"]
  /\ UNCHANGED <<rec, live, nextGen, nextPid>>

\* activation.go: buildCommittedRecord + saveState (selection and deployment
\* are written together by one atomic replace of state.json).
SwitchSaveCommitState ==
  /\ cli.pc = "saveCommitState"
  /\ rec' = [rec EXCEPT !.selection = cli.target,
                        !.depGen    = cli.candGen,
                        !.depProv   = pending.candidateProv,
                        !.instance  = cli.candidate]
  /\ cli' = [cli EXCEPT !.pc = "clearCommitPending"]
  /\ UNCHANGED <<pending, live, nextGen, nextPid>>

\* activation.go: clearPendingState.
SwitchClearPending ==
  /\ cli.pc = "clearCommitPending"
  /\ pending' = NoPending
  /\ cli' = NoCli
  /\ UNCHANGED <<rec, live, nextGen, nextPid>>

(***************************************************************************
 * Recovery: internal/app/recover.go recoverActivationPending()
 * Only the running-switch (WasRunning=true) path is modelled.
 ***************************************************************************)

RecoverStart ==
  /\ cli.pc = "idle"
  /\ cli' = [NoCli EXCEPT !.pc = "recStart", !.op = "recover"]
  /\ UNCHANGED <<rec, pending, live, nextGen, nextPid>>

RecStartNothing ==
  /\ cli.pc = "recStart"
  /\ ~pending.present
  /\ cli' = NoCli
  /\ UNCHANGED <<rec, pending, live, nextGen, nextPid>>

RecCommitted ==
  /\ cli.pc = "recStart"
  /\ PendingCommitted
  /\ cli' = [cli EXCEPT !.pc = "recClearCommitted"]
  /\ UNCHANGED <<rec, pending, live, nextGen, nextPid>>

RecClearCommitted ==
  /\ cli.pc = "recClearCommitted"
  /\ pending' = NoPending
  /\ cli' = NoCli
  /\ UNCHANGED <<rec, live, nextGen, nextPid>>

\* pendingCandidateInstances: stored pending.instance wins.
RecUseStoredCandidate ==
  /\ cli.pc = "recStart"
  /\ pending.present
  /\ ~PendingCommitted
  /\ pending.instance.pid /= 0
  /\ cli' = [cli EXCEPT !.pc = "recInspectCandidate",
                          !.candidate = pending.instance]
  /\ UNCHANGED <<rec, pending, live, nextGen, nextPid>>

\* pendingCandidateInstances: no stored identity, locate by candidate runtime.
RecLocateOne ==
  /\ cli.pc = "recStart"
  /\ pending.present
  /\ ~PendingCommitted
  /\ pending.instance.pid = 0
  /\ PendingLaunchPhase
  /\ Cardinality(CandidateMatches) = 1
  /\ LET found == CHOOSE p \in CandidateMatches : TRUE
     IN cli' = [cli EXCEPT !.pc = "recPersistLocated",
                              !.candidate = found]
  /\ UNCHANGED <<rec, pending, live, nextGen, nextPid>>

RecPersistLocated ==
  /\ cli.pc = "recPersistLocated"
  /\ pending' = [pending EXCEPT !.instance = cli.candidate]
  /\ cli' = [cli EXCEPT !.pc = "recInspectCandidate"]
  /\ UNCHANGED <<rec, live, nextGen, nextPid>>

RecLocateNone ==
  /\ cli.pc = "recStart"
  /\ pending.present
  /\ ~PendingCommitted
  /\ pending.instance.pid = 0
  /\ PendingLaunchPhase
  /\ Cardinality(CandidateMatches) = 0
  /\ cli' = [cli EXCEPT !.pc = "recNoCandidate"]
  /\ UNCHANGED <<rec, pending, live, nextGen, nextPid>>

RecLocateAmbiguous ==
  /\ cli.pc = "recStart"
  /\ pending.present
  /\ ~PendingCommitted
  /\ pending.instance.pid = 0
  /\ PendingLaunchPhase
  /\ Cardinality(CandidateMatches) > 1
  /\ cli' = NoCli
  /\ UNCHANGED <<rec, pending, live, nextGen, nextPid>>

RecNoLocate ==
  /\ cli.pc = "recStart"
  /\ pending.present
  /\ ~PendingCommitted
  /\ pending.instance.pid = 0
  /\ ~PendingLaunchPhase
  /\ cli' = [cli EXCEPT !.pc = "recNoCandidate"]
  /\ UNCHANGED <<rec, pending, live, nextGen, nextPid>>

\* inspectStoredInstance(candidate): running -> stop candidate; exited -> skip.
RecCandidateRunning ==
  /\ cli.pc = "recInspectCandidate"
  /\ cli.candidate \in live
  /\ live' = live \ {cli.candidate}
  /\ cli' = [cli EXCEPT !.pc = "recInspectPrevious"]
  /\ UNCHANGED <<rec, pending, nextGen, nextPid>>

RecCandidateExited ==
  /\ cli.pc = "recInspectCandidate"
  /\ ~(cli.candidate \in live)
  /\ cli' = [cli EXCEPT !.pc = "recInspectPrevious"]
  /\ UNCHANGED <<rec, pending, live, nextGen, nextPid>>

\* recoverPreviousBeforeReplacement: previous still live -> no live changes.
RecNoCandidatePreviousRunning ==
  /\ cli.pc = "recNoCandidate"
  /\ rec.instance \in live
  /\ cli' = [cli EXCEPT !.pc = "recClearNoChanges"]
  /\ UNCHANGED <<rec, pending, live, nextGen, nextPid>>

RecNoCandidatePreviousNotRunning ==
  /\ cli.pc = "recNoCandidate"
  /\ ~(rec.instance \in live)
  /\ cli' = [cli EXCEPT !.pc = "recInspectPrevious"]
  /\ UNCHANGED <<rec, pending, live, nextGen, nextPid>>

RecClearNoChanges ==
  /\ cli.pc = "recClearNoChanges"
  /\ pending' = NoPending
  /\ cli' = NoCli
  /\ UNCHANGED <<rec, live, nextGen, nextPid>>

\* recoverReplacementPrevious: previous already verified live -> skip launch+save.
RecPreviousRunning ==
  /\ cli.pc = "recInspectPrevious"
  /\ rec.instance \in live
  /\ cli' = [cli EXCEPT !.pc = "recClearRollback",
                          !.previousProc = rec.instance]
  /\ UNCHANGED <<rec, pending, live, nextGen, nextPid>>

\* recoverReplacementPrevious: launchRuntime(previous runtime path).
\* There is no pending field and no ProcessLocator lookup for this process.
RecLaunchPrevious ==
  /\ cli.pc = "recInspectPrevious"
  /\ ~(rec.instance \in live)
  /\ nextPid <= MaxPid
  /\ cli' = [cli EXCEPT !.pc = "recVerifyPrevious",
                          !.previousProc = Proc(nextPid, pending.previous)]
  /\ live' = live \cup {Proc(nextPid, pending.previous)}
  /\ nextPid' = nextPid + 1
  /\ UNCHANGED <<rec, pending, nextGen>>

\* verifyPreviousDeployment succeeds on the all-success path.
RecVerifyPrevious ==
  /\ cli.pc = "recVerifyPrevious"
  /\ cli' = [cli EXCEPT !.pc = "recSavePrevious"]
  /\ UNCHANGED <<rec, pending, live, nextGen, nextPid>>

\* recoverReplacementPrevious: saveState(record with previous instance).
RecSavePrevious ==
  /\ cli.pc = "recSavePrevious"
  /\ rec' = [rec EXCEPT !.instance = cli.previousProc]
  /\ cli' = [cli EXCEPT !.pc = "recClearRollback"]
  /\ UNCHANGED <<pending, live, nextGen, nextPid>>

RecClearRollback ==
  /\ cli.pc = "recClearRollback"
  /\ pending' = NoPending
  /\ cli' = NoCli
  /\ UNCHANGED <<rec, live, nextGen, nextPid>>

(***************************************************************************
 * Crash: mio dies; volatile command state is lost, durable files and live
 * child processes remain exactly as they are.
 ***************************************************************************)

Crash ==
  /\ cli.pc /= "idle"
  /\ cli' = NoCli
  /\ UNCHANGED <<rec, pending, live, nextGen, nextPid>>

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
  \/ RecoverStart
  \/ RecStartNothing
  \/ RecCommitted
  \/ RecClearCommitted
  \/ RecUseStoredCandidate
  \/ RecLocateOne
  \/ RecPersistLocated
  \/ RecLocateNone
  \/ RecLocateAmbiguous
  \/ RecNoLocate
  \/ RecCandidateRunning
  \/ RecCandidateExited
  \/ RecNoCandidatePreviousRunning
  \/ RecNoCandidatePreviousNotRunning
  \/ RecClearNoChanges
  \/ RecPreviousRunning
  \/ RecLaunchPrevious
  \/ RecVerifyPrevious
  \/ RecSavePrevious
  \/ RecClearRollback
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

\* After a command stops or crashes, every live owned mihomo process is
\* identifiable from durable state or pending recovery evidence, and a clean
\* state.json (no pending) records a live process exactly when one is live.
ProcessAccounting ==
  cli.pc = "idle" =>
    ( /\ \A p \in live : Accounted(p)
      /\ (~pending.present => (rec.instance.pid = 0 \/ rec.instance \in live)))

=============================================================================
