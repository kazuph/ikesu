---------------------------- MODULE JobLifecycle ----------------------------
(***************************************************************************)
(* Lifecycle of `ikesu run` jobs: the dispatch row (queued, running,      *)
(* cancelling, exited, cancelled), the processes behind it, the cancel    *)
(* monitors, and the server going away by live handoff or by restart.     *)
(*                                                                         *)
(* Two kinds of job:                                                       *)
(*  - managed (background `ikesu run`): server -> setsid supervisor ->    *)
(*    runner (the "monitor" process, mon) -> command in its own process   *)
(*    group. The runner writes <log>.runner after commit and <log>.result *)
(*    after the command exits (internal/server/job_runner.go).            *)
(*  - unmanaged (`ikesu run --pane`): a wrapper `ikesu __pane-run` runs in *)
(*    a new pane, marks the row running with its own PID and completes it *)
(*    itself (internal/cli/run.go:453-627). No .runner file.              *)
(*                                                                         *)
(* A process group is one unit: owner[p] = j while any member of job j's  *)
(* group with PGID p lives. A PGID is not reused while its group lives;   *)
(* once free it may be taken by an unrelated process ("other") = PID      *)
(* reuse. Start-time identity checks are modeled as comparing owners.     *)
(*                                                                         *)
(* Every store write is one SQL statement or transaction, so each is one *)
(* atomic step. CompleteJob is the CAS on the expected status plus the    *)
(* notice INSERT in one transaction (dispatch/job_completion.go:7-47).    *)
(* All jobs use completion "summary", so every CompleteJob that changes  *)
(* the row adds exactly one notice.                                       *)
(*                                                                         *)
(* The Fix* constants switch on the intended fixes; all FALSE is the code *)
(* at HEAD (5b46c135).                                                    *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets

CONSTANTS Jobs,                \* job ids (model values)
          Managed,             \* subset of Jobs started as background jobs
          PIDs,                \* PIDs / PGIDs, e.g. {1, 2}
          MaxRestarts,         \* bound on server restarts (crash/kill)
          MaxHandoffs,         \* bound on live handoffs
          PaneMayClose,        \* the user may close a pane-run pane
          PaneDbMayFail,       \* the wrapper may fail to open the DB (run.go:519)
          FixIdentity,         \* B8: unmanaged jobs keep the identity taken at
                               \*     start and compare it before signalling
          FixOrphanNotice,     \* B10/J07: abortOrphanedJobs completes through
                               \*     CompleteJob (with notice), also queued rows
          FixPaneLost,         \* J02: the server recovers an unmanaged running
                               \*     job whose process group is gone
          FixResumeCancel,     \* NEW: the server resumes an unmanaged cancel
                               \*     after handoff (like resumeJobCancel)
          FixCancelIdempotent, \* J03: cancel of a cancelling job succeeds
          FixStartAbort        \* NEW: a failed start kills and reaps the child
                               \*     before finishJob writes the row

Unmanaged == Jobs \ Managed
Active    == {"queued", "running", "cancelling"}
Terminal  == {"exited", "cancelled"}
Status    == {"none"} \cup Active \cup Terminal
Owners    == Jobs \cup {"free", "other"}
LiveWrap  == {"started", "marked", "unmarked"}
InFlight  == {"spawned", "marked", "committed"}

VARIABLES st,          \* dispatch row status
          notices,     \* jobs-room notice rows created for the job
          pid,         \* PGID of the job's group (0 = never spawned)
          rowPid,      \* runner_pid stored in the row (0 = none)
          owner,       \* owner[p]: who leads process group p
          mon,         \* managed: the runner (monitor) process is alive
          runnerFile,  \* managed: <log>.runner exists
          resultFile,  \* managed: <log>.result exists
          hs,          \* managed start handshake
          wrap,        \* unmanaged: wrapper state
          monitor,     \* server-side cancel monitor goroutine for the job
          monCap,      \* identity the unmanaged cancel monitor verifies
          srv,         \* "up", "handoff", "down"
          admit,       \* jobProcs admits new monitors (not stopping)
          restarts, handoffs,
          apiFailed,   \* the start request returned an error to its caller
          wrongSignal, \* history: a cancel signalled a group not owned by the job
          idemBroken   \* history: cancel of a cancelling job returned an error

vars == <<st, notices, pid, rowPid, owner, mon, runnerFile, resultFile, hs,
          wrap, monitor, monCap, srv, admit, restarts, handoffs, apiFailed,
          wrongSignal, idemBroken>>

GroupAlive(j) == pid[j] # 0 /\ owner[pid[j]] = j
OtherHeld     == {p \in PIDs : owner[p] = "other"}

\* CompleteJob(id, expected, status, ...): CAS + notice in one transaction.
CompleteSt(j, exp, new) == IF st[j] = exp THEN [st EXCEPT ![j] = new] ELSE st
CompleteN(j, exp)       == IF st[j] = exp THEN [notices EXCEPT ![j] = @ + 1] ELSE notices

\* The group of p dies; an unmanaged wrapper in it dies too.
KillOwner(p) == [owner EXCEPT ![p] = "free"]
WrapDead(k)  == IF k \in Unmanaged
                THEN [wrap EXCEPT ![k] = IF @ \in LiveWrap THEN "dead" ELSE @]
                ELSE wrap

Init == /\ st = [j \in Jobs |-> "none"]
        /\ notices = [j \in Jobs |-> 0]
        /\ pid = [j \in Jobs |-> 0]
        /\ rowPid = [j \in Jobs |-> 0]
        /\ owner = [p \in PIDs |-> "free"]
        /\ mon = [j \in Jobs |-> FALSE]
        /\ runnerFile = [j \in Jobs |-> FALSE]
        /\ resultFile = [j \in Jobs |-> FALSE]
        /\ hs = [j \in Jobs |-> "none"]
        /\ wrap = [j \in Jobs |-> "none"]
        /\ monitor = [j \in Jobs |-> FALSE]
        /\ monCap = [j \in Jobs |-> "none"]
        /\ srv = "up"
        /\ admit = TRUE
        /\ restarts = 0
        /\ handoffs = 0
        /\ apiFailed = [j \in Jobs |-> FALSE]
        /\ wrongSignal = FALSE
        /\ idemBroken = FALSE

(***************************************************************************)
(* Managed start: run.start runs on the app loop (handlers.go:13, :372).  *)
(***************************************************************************)
\* jobs.go:119 InsertPaneCommand -> row 'queued'.
MInsert(j) ==
    /\ j \in Managed /\ srv = "up" /\ st[j] = "none"
    /\ st' = [st EXCEPT ![j] = "queued"]
    /\ UNCHANGED <<notices, pid, rowPid, owner, mon, runnerFile, resultFile, hs,
                   wrap, monitor, monCap, srv, admit, restarts, handoffs,
                   apiFailed, wrongSignal, idemBroken>>

\* job_runner.go:287-291 supervisor (setsid), job_supervisor.go:85-89 runner,
\* job_runner.go:150-154 command in its own group (Setpgid).
MSpawn(j) ==
    /\ j \in Managed /\ srv = "up" /\ st[j] = "queued" /\ hs[j] = "none"
    /\ \E p \in PIDs :
          /\ owner[p] = "free"
          /\ owner' = [owner EXCEPT ![p] = j]
          /\ pid' = [pid EXCEPT ![j] = p]
    /\ mon' = [mon EXCEPT ![j] = TRUE]
    /\ hs' = [hs EXCEPT ![j] = "spawned"]
    /\ UNCHANGED <<st, notices, rowPid, runnerFile, resultFile, wrap, monitor,
                   monCap, srv, admit, restarts, handoffs, apiFailed,
                   wrongSignal, idemBroken>>

\* job_runner.go:309 MarkCommandRunning (store_jobs.go:187-193, WHERE 'queued').
MMark(j) ==
    /\ hs[j] = "spawned" /\ srv = "up" /\ st[j] = "queued"
    /\ st' = [st EXCEPT ![j] = "running"]
    /\ rowPid' = [rowPid EXCEPT ![j] = pid[j]]
    /\ hs' = [hs EXCEPT ![j] = "marked"]
    /\ UNCHANGED <<notices, pid, owner, mon, runnerFile, resultFile, wrap,
                   monitor, monCap, srv, admit, restarts, handoffs, apiFailed,
                   wrongSignal, idemBroken>>

\* job_runner.go:182-206: the runner receives commit and writes <log>.runner.
MCommit(j) ==
    /\ hs[j] = "marked" /\ srv = "up"
    /\ runnerFile' = [runnerFile EXCEPT ![j] = TRUE]
    /\ hs' = [hs EXCEPT ![j] = "committed"]
    /\ UNCHANGED <<st, notices, pid, rowPid, owner, mon, resultFile, wrap,
                   monitor, monCap, srv, admit, restarts, handoffs, apiFailed,
                   wrongSignal, idemBroken>>

\* job_runner.go:207-217 and :322-329: second ack, release.
MRelease(j) ==
    /\ hs[j] = "committed" /\ srv = "up"
    /\ hs' = [hs EXCEPT ![j] = "released"]
    /\ UNCHANGED <<st, notices, pid, rowPid, owner, mon, runnerFile, resultFile,
                   wrap, monitor, monCap, srv, admit, restarts, handoffs,
                   apiFailed, wrongSignal, idemBroken>>

\* A server-side step of the handshake fails (DB error, decode error,
\* deadline): startJobRunner returns, jobs.go:124-126 finishJob
\* (jobs.go:176-181: running -> exited, else -> cancelled, no notice) and
\* the API returns an error. At HEAD the runner kills its child only after
\* it notices the closed socket (job_runner.go:164-185), concurrently.
MStartFail(j) ==
    /\ hs[j] \in InFlight /\ srv = "up"
    /\ st' = [st EXCEPT ![j] = IF @ = "running" THEN "exited"
                               ELSE IF @ \in Active THEN "cancelled" ELSE @]
    /\ apiFailed' = [apiFailed EXCEPT ![j] = TRUE]
    /\ IF FixStartAbort
       THEN /\ owner' = IF GroupAlive(j) THEN KillOwner(pid[j]) ELSE owner
            /\ mon' = [mon EXCEPT ![j] = FALSE]
            /\ hs' = [hs EXCEPT ![j] = "aborted"]
       ELSE /\ hs' = [hs EXCEPT ![j] = "failed"]
            /\ UNCHANGED <<owner, mon>>
    /\ UNCHANGED <<notices, pid, rowPid, runnerFile, resultFile, wrap, monitor,
                   monCap, srv, admit, restarts, handoffs, wrongSignal,
                   idemBroken>>

\* job_runner.go:164-172 abort (SIGKILL to the group), also
\* job_supervisor.go:143-151. The runner exits without a result.
MRunnerAbort(j) ==
    /\ hs[j] = "failed"
    /\ owner' = IF GroupAlive(j) THEN KillOwner(pid[j]) ELSE owner
    /\ mon' = [mon EXCEPT ![j] = FALSE]
    /\ hs' = [hs EXCEPT ![j] = "aborted"]
    /\ UNCHANGED <<st, notices, pid, rowPid, runnerFile, resultFile, wrap,
                   monitor, monCap, srv, admit, restarts, handoffs, apiFailed,
                   wrongSignal, idemBroken>>

\* The command (and its group) exits: job_runner.go:218 cmd.Wait returns.
\* Abstraction: commands only exit after the handshake released them.
MCmdExit(j) ==
    /\ j \in Managed /\ hs[j] = "released" /\ GroupAlive(j)
    /\ owner' = KillOwner(pid[j])
    /\ UNCHANGED <<st, notices, pid, rowPid, mon, runnerFile, resultFile, hs,
                   wrap, monitor, monCap, srv, admit, restarts, handoffs,
                   apiFailed, wrongSignal, idemBroken>>

\* job_runner.go:238-261: the runner writes <log>.result and exits.
MWriteResult(j) ==
    /\ j \in Managed /\ hs[j] = "released" /\ mon[j] /\ ~GroupAlive(j)
    /\ resultFile' = [resultFile EXCEPT ![j] = TRUE]
    /\ mon' = [mon EXCEPT ![j] = FALSE]
    /\ UNCHANGED <<st, notices, pid, rowPid, owner, runnerFile, hs, wrap,
                   monitor, monCap, srv, admit, restarts, handoffs, apiFailed,
                   wrongSignal, idemBroken>>

\* The runner dies without a result (crash, OOM kill): job_loss.go's case.
MMonitorDies(j) ==
    /\ mon[j] /\ hs[j] = "released"
    /\ mon' = [mon EXCEPT ![j] = FALSE]
    /\ UNCHANGED <<st, notices, pid, rowPid, owner, runnerFile, resultFile, hs,
                   wrap, monitor, monCap, srv, admit, restarts, handoffs,
                   apiFailed, wrongSignal, idemBroken>>

(***************************************************************************)
(* Unmanaged (pane) jobs                                                  *)
(***************************************************************************)
\* jobs.go:153 paneSplit starts the wrapper, jobs.go:165 inserts 'queued'.
PInsert(j) ==
    /\ j \in Unmanaged /\ srv = "up" /\ st[j] = "none"
    /\ \E p \in PIDs :
          /\ owner[p] = "free"
          /\ owner' = [owner EXCEPT ![p] = j]
          /\ pid' = [pid EXCEPT ![j] = p]
    /\ st' = [st EXCEPT ![j] = "queued"]
    /\ wrap' = [wrap EXCEPT ![j] = "started"]
    /\ UNCHANGED <<notices, rowPid, mon, runnerFile, resultFile, hs, monitor,
                   monCap, srv, admit, restarts, handoffs, apiFailed,
                   wrongSignal, idemBroken>>

\* run.go:519-522: MarkCommandRunning(jobID, os.Getpid()) straight on the DB.
PMark(j) ==
    /\ wrap[j] = "started"
    /\ st' = IF st[j] = "queued" THEN [st EXCEPT ![j] = "running"] ELSE st
    /\ rowPid' = IF st[j] = "queued" THEN [rowPid EXCEPT ![j] = pid[j]] ELSE rowPid
    /\ wrap' = [wrap EXCEPT ![j] = "marked"]
    /\ UNCHANGED <<notices, pid, owner, mon, runnerFile, resultFile, hs,
                   monitor, monCap, srv, admit, restarts, handoffs, apiFailed,
                   wrongSignal, idemBroken>>

\* run.go:519: dispatch.Open fails; the row stays 'queued'.
PMarkFail(j) ==
    /\ PaneDbMayFail /\ wrap[j] = "started"
    /\ wrap' = [wrap EXCEPT ![j] = "unmarked"]
    /\ UNCHANGED <<st, notices, pid, rowPid, owner, mon, runnerFile, resultFile,
                   hs, monitor, monCap, srv, admit, restarts, handoffs,
                   apiFailed, wrongSignal, idemBroken>>

\* The command exits; run.go:598-604 CompleteJob(running -> exited, notice);
\* then the pane closes (run.go:610-618) or the wrapper execs a login shell
\* in the same PID (run.go:623-624), an unrelated process from then on.
PFinish(j) ==
    /\ wrap[j] \in {"marked", "unmarked"} /\ GroupAlive(j)
    /\ st' = CompleteSt(j, "running", "exited")
    /\ notices' = CompleteN(j, "running")
    /\ \E next \in {"free", "other"} : owner' = [owner EXCEPT ![pid[j]] = next]
    /\ wrap' = [wrap EXCEPT ![j] = "done"]
    /\ UNCHANGED <<pid, rowPid, mon, runnerFile, resultFile, hs, monitor, monCap,
                   srv, admit, restarts, handoffs, apiFailed, wrongSignal,
                   idemBroken>>

\* J02: the user closes the pane; the wrapper dies before CompleteJob.
PPaneClose(j) ==
    /\ PaneMayClose /\ wrap[j] \in LiveWrap /\ GroupAlive(j)
    /\ owner' = KillOwner(pid[j])
    /\ wrap' = [wrap EXCEPT ![j] = "dead"]
    /\ UNCHANGED <<st, notices, pid, rowPid, mon, runnerFile, resultFile, hs,
                   monitor, monCap, srv, admit, restarts, handoffs, apiFailed,
                   wrongSignal, idemBroken>>

(***************************************************************************)
(* PID reuse by unrelated processes. At most |PIDs| - |Jobs| are taken    *)
(* this way, so a job that still has to spawn always finds a free PID.    *)
(***************************************************************************)
OtherTake(p) ==
    /\ owner[p] = "free"
    /\ Cardinality(OtherHeld) < Cardinality(PIDs) - Cardinality(Jobs)
    /\ owner' = [owner EXCEPT ![p] = "other"]
    /\ UNCHANGED <<st, notices, pid, rowPid, mon, runnerFile, resultFile, hs,
                   wrap, monitor, monCap, srv, admit, restarts, handoffs,
                   apiFailed, wrongSignal, idemBroken>>

OtherExit(p) ==
    /\ owner[p] = "other"
    /\ owner' = [owner EXCEPT ![p] = "free"]
    /\ UNCHANGED <<st, notices, pid, rowPid, mon, runnerFile, resultFile, hs,
                   wrap, monitor, monCap, srv, admit, restarts, handoffs,
                   apiFailed, wrongSignal, idemBroken>>

(***************************************************************************)
(* run.cancel (jobs.go:195-277), on the app loop.                         *)
(***************************************************************************)
\* startJobMonitor (job_monitor.go:21-37): refused while stopping or when a
\* monitor for the job already runs.
StartMon(j, cap) ==
    /\ monitor' = IF admit /\ ~monitor[j] THEN [monitor EXCEPT ![j] = TRUE] ELSE monitor
    /\ monCap' = IF admit /\ ~monitor[j] THEN [monCap EXCEPT ![j] = cap] ELSE monCap

\* jobs.go:209-212: any status but running is an error and changes nothing.
CancelNotRunning(j) ==
    /\ srv = "up" /\ st[j] \notin {"none", "running"}
    /\ idemBroken' = (idemBroken \/ (st[j] = "cancelling" /\ ~FixCancelIdempotent))
    /\ UNCHANGED <<st, notices, pid, rowPid, owner, mon, runnerFile, resultFile,
                   hs, wrap, monitor, monCap, srv, admit, restarts, handoffs,
                   apiFailed, wrongSignal>>

\* Managed branch (.runner valid, jobs.go:227-233): runManagedCancel
\* (job_monitor.go:164-205). The identity check passes iff the group is j's.
\* MarkCommandCancelling (:182), SIGTERM (:192) which the group may survive,
\* resumeJobCancel (:204) starts the monitor.
CancelManaged(j) ==
    /\ srv = "up" /\ st[j] = "running" /\ runnerFile[j]
    /\ st' = [st EXCEPT ![j] = "cancelling"]
    /\ \/ owner' = owner
       \/ GroupAlive(j) /\ owner' = KillOwner(pid[j])
    /\ StartMon(j, j)
    /\ UNCHANGED <<notices, pid, rowPid, mon, runnerFile, resultFile, hs, wrap,
                   srv, admit, restarts, handoffs, apiFailed, wrongSignal,
                   idemBroken>>

\* Unmanaged branch (no .runner: pane jobs, and managed jobs before commit).
\* p = runner_pid from the row.
\* - p free (kill(p,0) = ESRCH and no group): recordCancellation
\*   (jobs.go:235-245, :357) running -> cancelled with notice.
\* - FixIdentity: identity stored at start differs => j's group is gone.
CancelUnmanagedGone(j) ==
    LET p == rowPid[j] IN
    /\ srv = "up" /\ st[j] = "running" /\ ~runnerFile[j]
    /\ \/ owner[p] = "free"
       \/ FixIdentity /\ owner[p] # j
    /\ st' = CompleteSt(j, "running", "cancelled")
    /\ notices' = CompleteN(j, "running")
    /\ UNCHANGED <<pid, rowPid, owner, mon, runnerFile, resultFile, hs, wrap,
                   monitor, monCap, srv, admit, restarts, handoffs, apiFailed,
                   wrongSignal, idemBroken>>

\* - p is a live group leader: getpgid check (jobs.go:252), identity taken
\*   NOW (jobs.go:256, B8), MarkCommandCancelling (:260), SIGTERM to -p
\*   (:268), monitor finishCancel with that identity (:270-273). TERM kills
\*   the wrapper; other members may survive it.
CancelUnmanagedSignal(j) ==
    LET p == rowPid[j]
        t == owner[p] IN
    /\ srv = "up" /\ st[j] = "running" /\ ~runnerFile[j]
    /\ t # "free"
    /\ FixIdentity => t = j
    /\ st' = [st EXCEPT ![j] = "cancelling"]
    /\ wrongSignal' = (wrongSignal \/ t # j)
    /\ wrap' = WrapDead(t)
    /\ \/ owner' = owner
       \/ owner' = KillOwner(p)
    /\ StartMon(j, t)
    /\ UNCHANGED <<notices, pid, rowPid, mon, runnerFile, resultFile, hs, srv,
                   admit, restarts, handoffs, apiFailed, idemBroken>>

(***************************************************************************)
(* Cancel monitors (goroutines of the current server).                    *)
(***************************************************************************)
\* resumeJobCancel (job_monitor.go:208-284) for a managed job.
MonManaged(j) ==
    /\ srv = "up" /\ monitor[j] /\ runnerFile[j]
    /\ IF st[j] # "cancelling"
       THEN \* :218-220 nothing to do
            /\ monitor' = [monitor EXCEPT ![j] = FALSE]
            /\ UNCHANGED <<st, notices, owner>>
       ELSE IF GroupAlive(j)
       THEN \* :240-270 TERM / KILL to the verified group
            /\ owner' = KillOwner(pid[j])
            /\ UNCHANGED <<st, notices, monitor>>
       ELSE \* :276-283 -> recordCancellation (jobs.go:328-349): complete when
            \* the result exists or the runner is gone, else return and let
            \* reconcile start the monitor again.
            /\ monitor' = [monitor EXCEPT ![j] = FALSE]
            /\ IF resultFile[j] \/ ~mon[j]
               THEN /\ st' = CompleteSt(j, "cancelling", "cancelled")
                    /\ notices' = CompleteN(j, "cancelling")
               ELSE UNCHANGED <<st, notices>>
            /\ UNCHANGED owner
    /\ UNCHANGED <<pid, rowPid, mon, runnerFile, resultFile, hs, wrap, monCap,
                   srv, admit, restarts, handoffs, apiFailed, wrongSignal,
                   idemBroken>>

\* finishCancel (jobs.go:293-312) for an unmanaged job: waitJobGroupGone on
\* p, then cancelIfCancelling (jobs.go:317-327); else SIGKILL through
\* signalCancellationGroup, which verifies the identity captured at cancel
\* time (job_monitor.go:138-148) and refuses on a mismatch, leaving the row
\* 'cancelling' (jobs.go:303-305).
MonUnmanaged(j) ==
    LET p == rowPid[j] IN
    /\ srv = "up" /\ monitor[j] /\ ~runnerFile[j]
    /\ IF st[j] # "cancelling"
       THEN /\ monitor' = [monitor EXCEPT ![j] = FALSE]
            /\ UNCHANGED <<st, notices, owner, wrap, wrongSignal>>
       ELSE IF owner[p] = "free" \/ (FixIdentity /\ owner[p] # j)
       THEN /\ st' = CompleteSt(j, "cancelling", "cancelled")
            /\ notices' = CompleteN(j, "cancelling")
            /\ monitor' = [monitor EXCEPT ![j] = FALSE]
            /\ UNCHANGED <<owner, wrap, wrongSignal>>
       ELSE IF owner[p] = monCap[j]
       THEN /\ owner' = KillOwner(p)
            /\ wrap' = WrapDead(owner[p])
            /\ wrongSignal' = (wrongSignal \/ owner[p] # j)
            /\ UNCHANGED <<st, notices, monitor>>
       ELSE /\ monitor' = [monitor EXCEPT ![j] = FALSE]
            /\ UNCHANGED <<st, notices, owner, wrap, wrongSignal>>
    /\ UNCHANGED <<pid, rowPid, mon, runnerFile, resultFile, hs, monCap, srv,
                   admit, restarts, handoffs, apiFailed, idemBroken>>

(***************************************************************************)
(* reconcileJobResults (job_runner.go:357-401), run by jobCacheLoop        *)
(* (job_cache.go:67-139) off the app loop; also on the retiring server    *)
(* during a handoff. It only looks at rows with a valid .runner (:363-366).*)
(***************************************************************************)
Reconciling == srv \in {"up", "handoff"}

\* :375-398 result present -> CompleteJob(running -> exited, notice).
RecDone(j) ==
    /\ Reconciling /\ st[j] = "running" /\ runnerFile[j] /\ resultFile[j]
    /\ st' = [st EXCEPT ![j] = "exited"]
    /\ notices' = [notices EXCEPT ![j] = @ + 1]
    /\ UNCHANGED <<pid, rowPid, owner, mon, runnerFile, resultFile, hs, wrap,
                   monitor, monCap, srv, admit, restarts, handoffs, apiFailed,
                   wrongSignal, idemBroken>>

\* :377 recoverLostJob (job_loss.go:54-110): runner gone, group gone, no
\* result -> exited with exit=unknown and a notice ("lost").
RecLost(j) ==
    /\ Reconciling /\ st[j] = "running" /\ runnerFile[j] /\ ~resultFile[j]
    /\ ~mon[j] /\ ~GroupAlive(j)
    /\ st' = [st EXCEPT ![j] = "exited"]
    /\ notices' = [notices EXCEPT ![j] = @ + 1]
    /\ UNCHANGED <<pid, rowPid, owner, mon, runnerFile, resultFile, hs, wrap,
                   monitor, monCap, srv, admit, restarts, handoffs, apiFailed,
                   wrongSignal, idemBroken>>

\* :371-373 resumeJobCancel for a managed cancelling row.
RecResume(j) ==
    /\ Reconciling /\ admit /\ st[j] = "cancelling" /\ runnerFile[j] /\ ~monitor[j]
    /\ monitor' = [monitor EXCEPT ![j] = TRUE]
    /\ monCap' = [monCap EXCEPT ![j] = j]
    /\ UNCHANGED <<st, notices, pid, rowPid, owner, mon, runnerFile, resultFile,
                   hs, wrap, srv, admit, restarts, handoffs, apiFailed,
                   wrongSignal, idemBroken>>

\* FixResumeCancel: the same for an unmanaged cancelling row, with the
\* identity stored at start.
RecResumeU(j) ==
    /\ FixResumeCancel
    /\ Reconciling /\ admit /\ st[j] = "cancelling" /\ ~runnerFile[j] /\ ~monitor[j]
    /\ monitor' = [monitor EXCEPT ![j] = TRUE]
    /\ monCap' = [monCap EXCEPT ![j] = j]
    /\ UNCHANGED <<st, notices, pid, rowPid, owner, mon, runnerFile, resultFile,
                   hs, wrap, srv, admit, restarts, handoffs, apiFailed,
                   wrongSignal, idemBroken>>

\* FixPaneLost: a running row without .runner whose stored identity no
\* longer leads a live group -> exited (exit unknown) with a notice. A
\* queued pane row whose wrapper (identity recorded by runStartPane) is
\* gone before it marked the row -> cancelled with a notice.
RecLostU(j) ==
    /\ FixPaneLost
    /\ Reconciling /\ ~runnerFile[j] /\ ~GroupAlive(j)
    /\ \/ st[j] = "running"
       \/ st[j] = "queued" /\ j \in Unmanaged
    /\ st' = [st EXCEPT ![j] = IF @ = "running" THEN "exited" ELSE "cancelled"]
    /\ notices' = [notices EXCEPT ![j] = @ + 1]
    /\ UNCHANGED <<pid, rowPid, owner, mon, runnerFile, resultFile, hs, wrap,
                   monitor, monCap, srv, admit, restarts, handoffs, apiFailed,
                   wrongSignal, idemBroken>>

(***************************************************************************)
(* Server live handoff and restart                                        *)
(***************************************************************************)
\* liveHandoff runs on the app loop, so no run.start / run.cancel is in
\* flight. handoff.go:192 stopJobMonitors (job_monitor.go:50-61): the
\* monitors stop and admission closes. Panes survive.
HandoffBegin ==
    /\ srv = "up" /\ handoffs < MaxHandoffs
    /\ \A j \in Jobs : hs[j] \notin InFlight
    /\ srv' = "handoff"
    /\ admit' = FALSE
    /\ monitor' = [j \in Jobs |-> FALSE]
    /\ monCap' = [j \in Jobs |-> "none"]
    /\ UNCHANGED <<st, notices, pid, rowPid, owner, mon, runnerFile, resultFile,
                   hs, wrap, restarts, handoffs, apiFailed, wrongSignal,
                   idemBroken>>

\* Commit: the importer starts with fresh jobProcs and skips
\* abortOrphanedJobs (server.go:806-810). Rollback: handoff.go:193-197
\* restartJobMonitors reopens admission but does not restart the stopped
\* monitors. For jobs both outcomes are the same step.
HandoffEnd ==
    /\ srv = "handoff"
    /\ srv' = "up"
    /\ admit' = TRUE
    /\ handoffs' = handoffs + 1
    /\ UNCHANGED <<st, notices, pid, rowPid, owner, mon, runnerFile, resultFile,
                   hs, wrap, monitor, monCap, restarts, apiFailed, wrongSignal,
                   idemBroken>>

\* The server stops or crashes. cleanup (server.go:842-897): monitors stop,
\* sup.KillAll kills the panes (:879-881) and with them pane-run wrappers.
\* An in-flight run.start loses its socket; the runner aborts and kills
\* its child (job_runner.go:164-185). Abstraction: that abort completes
\* before the next server starts.
RestartStop ==
    /\ srv = "up" /\ restarts < MaxRestarts
    /\ srv' = "down"
    /\ admit' = FALSE
    /\ monitor' = [j \in Jobs |-> FALSE]
    /\ monCap' = [j \in Jobs |-> "none"]
    /\ owner' = [p \in PIDs |->
                   IF \/ /\ owner[p] \in Unmanaged
                         /\ wrap[owner[p]] \in LiveWrap
                      \/ /\ owner[p] \in Managed
                         /\ hs[owner[p]] \in InFlight \cup {"failed"}
                   THEN "free" ELSE owner[p]]
    /\ wrap' = [j \in Jobs |-> IF wrap[j] \in LiveWrap THEN "dead" ELSE wrap[j]]
    /\ mon' = [j \in Jobs |-> IF hs[j] \in InFlight \cup {"failed"} THEN FALSE ELSE mon[j]]
    /\ hs' = [j \in Jobs |-> IF hs[j] \in InFlight \cup {"failed"} THEN "aborted" ELSE hs[j]]
    /\ apiFailed' = [j \in Jobs |-> apiFailed[j] \/ hs[j] \in InFlight]
    /\ UNCHANGED <<st, notices, pid, rowPid, runnerFile, resultFile, restarts,
                   handoffs, wrongSignal, idemBroken>>

\* The next server starts and runs abortOrphanedJobs (server.go:808-810,
\* jobs.go:403-420): rows 'running'/'cancelling' without a valid .runner
\* (:414) become 'cancelled' by MarkCommandCancelled, with no notice and no
\* signal (B10), even while members of the group still live.
\* FixOrphanNotice: CompleteJob with a notice, only once the group is gone
\* (a live cancelling group is left to the resumed monitor), and for
\* 'queued' rows too (their start died with the old server).
Orphan(j) ==
    IF FixOrphanNotice
    THEN st[j] \in Active /\ ~runnerFile[j] /\ ~GroupAlive(j)
    ELSE st[j] \in {"running", "cancelling"} /\ ~runnerFile[j]

RestartStart ==
    /\ srv = "down"
    /\ srv' = "up"
    /\ admit' = TRUE
    /\ restarts' = restarts + 1
    /\ st' = [j \in Jobs |-> IF Orphan(j) THEN "cancelled" ELSE st[j]]
    /\ notices' = [j \in Jobs |-> IF FixOrphanNotice /\ Orphan(j)
                                  THEN notices[j] + 1 ELSE notices[j]]
    /\ UNCHANGED <<pid, rowPid, owner, mon, runnerFile, resultFile, hs, wrap,
                   monitor, monCap, handoffs, apiFailed, wrongSignal,
                   idemBroken>>

(***************************************************************************)
(* Specification                                                          *)
(***************************************************************************)
JobStep(j) ==
    \/ MInsert(j) \/ MSpawn(j) \/ MMark(j) \/ MCommit(j) \/ MRelease(j)
    \/ MStartFail(j) \/ MRunnerAbort(j) \/ MCmdExit(j) \/ MWriteResult(j)
    \/ MMonitorDies(j)
    \/ PInsert(j) \/ PMark(j) \/ PMarkFail(j) \/ PFinish(j) \/ PPaneClose(j)
    \/ CancelNotRunning(j) \/ CancelManaged(j)
    \/ CancelUnmanagedGone(j) \/ CancelUnmanagedSignal(j)
    \/ MonManaged(j) \/ MonUnmanaged(j)
    \/ RecDone(j) \/ RecLost(j) \/ RecResume(j) \/ RecResumeU(j) \/ RecLostU(j)

Next ==
    \/ \E j \in Jobs : JobStep(j)
    \/ \E p \in PIDs : OtherTake(p) \/ OtherExit(p)
    \/ HandoffBegin \/ HandoffEnd \/ RestartStop \/ RestartStart

Spec == Init /\ [][Next]_vars

\* Weak fairness for everything the code does by itself. No fairness for
\* user and environment steps: inserting, cancelling, closing a pane, PID
\* reuse, runner crashes, start failures, DB failures, handoff and restart
\* starts. Commands are assumed to terminate (MCmdExit, PFinish).
Fairness ==
    /\ \A j \in Jobs :
          /\ WF_vars(MSpawn(j)) /\ WF_vars(MMark(j)) /\ WF_vars(MCommit(j))
          /\ WF_vars(MRelease(j)) /\ WF_vars(MRunnerAbort(j))
          /\ WF_vars(MCmdExit(j)) /\ WF_vars(MWriteResult(j))
          /\ WF_vars(PMark(j)) /\ WF_vars(PFinish(j))
          /\ WF_vars(MonManaged(j)) /\ WF_vars(MonUnmanaged(j))
          /\ WF_vars(RecDone(j)) /\ WF_vars(RecLost(j)) /\ WF_vars(RecResume(j))
          /\ WF_vars(RecResumeU(j)) /\ WF_vars(RecLostU(j))
    /\ WF_vars(HandoffEnd) /\ WF_vars(RestartStart)

FairSpec == Spec /\ Fairness

(***************************************************************************)
(* Properties                                                             *)
(***************************************************************************)
TypeOK ==
    /\ st \in [Jobs -> Status]
    /\ notices \in [Jobs -> Nat]
    /\ pid \in [Jobs -> PIDs \cup {0}]
    /\ rowPid \in [Jobs -> PIDs \cup {0}]
    /\ owner \in [PIDs -> Owners]
    /\ mon \in [Jobs -> BOOLEAN]
    /\ runnerFile \in [Jobs -> BOOLEAN]
    /\ resultFile \in [Jobs -> BOOLEAN]
    /\ hs \in [Jobs -> {"none", "released", "failed", "aborted"} \cup InFlight]
    /\ wrap \in [Jobs -> {"none", "done", "dead"} \cup LiveWrap]
    /\ monitor \in [Jobs -> BOOLEAN]
    /\ monCap \in [Jobs -> Owners \cup {"none"}]
    /\ srv \in {"up", "handoff", "down"}
    /\ admit \in BOOLEAN
    /\ restarts \in 0..MaxRestarts
    /\ handoffs \in 0..MaxHandoffs
    /\ apiFailed \in [Jobs -> BOOLEAN]
    /\ wrongSignal \in BOOLEAN
    /\ idemBroken \in BOOLEAN

\* A job never gets two completion notices.
NoticeAtMostOnce == \A j \in Jobs : notices[j] <= 1

\* A job that ended gets exactly one notice, unless its start request
\* already returned an error to the caller (J01).
NoticeExactlyOnce ==
    \A j \in Jobs : st[j] \in Terminal /\ ~apiFailed[j] => notices[j] = 1

\* Cancellation only signals the job's own process group (B8).
SignalOnlyOwned == ~wrongSignal

\* A cancelled job has no live process group (escaped grandchildren that
\* left the group are outside the model).
CancelledImpliesDead == \A j \in Jobs : st[j] = "cancelled" => ~GroupAlive(j)

\* Cancelling a job that is already cancelling is not an error (J03).
CancelIdempotent == ~idemBroken

\* Row transitions follow the SQL WHERE clauses (LegalTransitions), and a
\* terminal row and its notices never change again: cancel after exit is a
\* no-op (TerminalAbsorbing).
Legal(a, b) ==
    \/ a = b
    \/ <<a, b>> \in {<<"none", "queued">>, <<"queued", "running">>,
                     <<"queued", "cancelled">>, <<"running", "exited">>,
                     <<"running", "cancelling">>, <<"running", "cancelled">>,
                     <<"cancelling", "cancelled">>}
LegalTransitions == [][\A j \in Jobs : Legal(st[j], st'[j])]_vars
TerminalAbsorbing ==
    [][\A j \in Jobs : st[j] \in Terminal => st'[j] = st[j] /\ notices'[j] = notices[j]]_vars

\* Liveness (with FairSpec).
CancelCompletes == \A j \in Jobs : st[j] = "cancelling" ~> st[j] = "cancelled"
JobsEnd == \A j \in Jobs : st[j] \in Active ~> st[j] \in Terminal
=============================================================================
