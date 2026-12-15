---------------------------- MODULE LiveHandoff ----------------------------
(***************************************************************************)
(* Two-phase live handoff between the retiring server ("old") and the    *)
(* importer it spawns ("child").                                           *)
(*                                                                         *)
(*   old  : internal/server/handoff.go liveHandoff (:142-243) and          *)
(*          transferHandoff (:245-417); exit in server.go:832-835 and      *)
(*          cleanup (:842-897).                                            *)
(*   child: handoff.go RunHandoffImport (:100-125), restoreLive            *)
(*          (:436-483) and the importer branch of runEndpointWithClock     *)
(*          (server.go:743-797, apiLoop at :824).                          *)
(*                                                                         *)
(* The control socket is two FIFO queues (toChild, toOld).  Time is        *)
(* abstracted to two deadline flags:                                       *)
(*   oldExpired   - the 30 s transfer deadline (handoff.go:223, :305-306)  *)
(*                  that bounds every Decode/Encode of the old side.       *)
(*   childExpired - the importer's 30 s deadline (handoff.go:108).  The    *)
(*                  child is spawned after the old deadline was set, so    *)
(*                  the child deadline can only pass after the old one.    *)
(* A Go Read whose deadline has passed fails even when data is buffered,   *)
(* so every receive may fail once the deadline flag is set.                *)
(*                                                                         *)
(* Fix flags (all FALSE = the code at HEAD):                               *)
(*   FixChildExitOnRunningFail - the child exits when it cannot send       *)
(*       "running" instead of falling through to apiLoop                   *)
(*       (server.go:782-785 then :824).                                    *)
(*   FixPumpAfterFinal - the child starts its PTY pumps only after the     *)
(*       old server has accepted "running" (final message or EOF after     *)
(*       commit), not right after "commit" (handoff.go:481).               *)
(*   FixFinalDeadline - the old server clears the 30 s write deadline      *)
(*       before sending mail_input_times/PendingInputs (handoff.go:409),   *)
(*       whose Encode error is ignored today.                              *)
(*   FixExitWaitsReply - the retiring process writes the ok reply before   *)
(*       it exits; today cleanup waits for in-flight API responses at      *)
(*       most 500 ms (server.go:870-876) while the handoff goroutine may   *)
(*       still be in flushClosedClients (handoff.go:230).                  *)
(***************************************************************************)
EXTENDS Naturals, Sequences

CONSTANTS FixChildExitOnRunningFail, FixPumpAfterFinal, FixFinalDeadline,
          FixExitWaitsReply

VARIABLES old,          \* program counter of the retiring server
          child,        \* program counter of the importer
          toChild,      \* control messages old -> child
          toOld,        \* control messages child -> old
          oldAccept,    \* old runs apiLoop/clientLoop on the listeners
          childAccept,  \* child runs apiLoop/clientLoop on the listeners
          oldReading,   \* old's PTY pumps run
          childReading, \* child's PTY pumps run
          consumed,     \* the child has read PTY output (lost if it is killed)
          inputFrozen,  \* s.inputHandoffFrozen on the old server
          oldExpired, childExpired,
          ctlClosed,    \* old closed its end of the control socket
          inputLost,    \* PendingInputs taken from old never reached child
          ledgerWaited, \* the ledger wait already happened (bounded to once)
          reply         \* what the caller of server.live_handoff got

vars == <<old, child, toChild, toOld, oldAccept, childAccept, oldReading,
          childReading, consumed, inputFrozen, oldExpired, childExpired,
          ctlClosed, inputLost, ledgerWaited, reply>>

OldStates == {"idle", "draining", "ledger", "ledgerWait", "paused", "spawned",
              "gotIdentity", "stateSent", "readyRecv", "lnClosed", "commitSent",
              "committed", "finalSent", "retired", "replied", "exited",
              "rbKill", "rbResume", "rbUnfreeze", "rbReply", "rolledBack"}
ChildStates == {"none", "hello", "awaitState", "restored", "awaitCommit",
                "started", "encodeFailed", "retiring", "awaitFinal",
                "resumed", "serving", "dead"}
Msgs == {"identity", "state", "ready", "error", "commit", "running", "final"}

Init == /\ old = "idle"
        /\ child = "none"
        /\ toChild = <<>>
        /\ toOld = <<>>
        /\ oldAccept = TRUE
        /\ childAccept = FALSE
        /\ oldReading = TRUE
        /\ childReading = FALSE
        /\ consumed = FALSE
        /\ inputFrozen = FALSE
        /\ oldExpired = FALSE
        /\ childExpired = FALSE
        /\ ctlClosed = FALSE
        /\ inputLost = FALSE
        /\ ledgerWaited = FALSE
        /\ reply = "none"

ChildAlive == child \notin {"none", "dead"}
\* Old reads EOF when the child is gone and nothing is left to read.
OldEOF == child = "dead" /\ toOld = <<>>
\* Stages that run under the 30 s transfer deadline (handoff.go:223-225).
TransferStages == {"paused", "spawned", "gotIdentity", "stateSent", "readyRecv",
                   "lnClosed", "commitSent", "committed"}

-----------------------------------------------------------------------------
(* Old server                                                              *)

\* handoff.go:160-173 freezes input on the app loop.
Freeze == /\ old = "idle"
          /\ old' = "draining" /\ inputFrozen' = TRUE
          /\ UNCHANGED <<child, toChild, toOld, oldAccept, childAccept, oldReading,
                         childReading, consumed, oldExpired, childExpired, ctlClosed,
                         inputLost, ledgerWaited, reply>>

\* handoff.go:181-189 waits for accepted pane input, bounded by handoffWait.
DrainOk == /\ old = "draining"
           /\ old' = "ledger"
           /\ UNCHANGED <<child, toChild, toOld, oldAccept, childAccept, oldReading,
                          childReading, consumed, inputFrozen, oldExpired, childExpired,
                          ctlClosed, inputLost, ledgerWaited, reply>>
DrainTimeout == /\ old = "draining"
                /\ old' = "rbUnfreeze"
                /\ UNCHANGED <<child, toChild, toOld, oldAccept, childAccept, oldReading,
                               childReading, consumed, inputFrozen, oldExpired, childExpired,
                               ctlClosed, inputLost, ledgerWaited, reply>>

\* handoff.go:209-217, 236-241: a running ledger write makes the handoff
\* wait for ledgerIdle.  This await has no timeout of its own; it ends only
\* when the ledger goes idle or the API request context is cancelled.  The
\* model allows one such wait.
LedgerBusy == /\ old = "ledger" /\ ~ledgerWaited
              /\ old' = "ledgerWait" /\ ledgerWaited' = TRUE
              /\ UNCHANGED <<child, toChild, toOld, oldAccept, childAccept, oldReading,
                             childReading, consumed, inputFrozen, oldExpired, childExpired,
                             ctlClosed, inputLost, reply>>
LedgerIdle == /\ old = "ledgerWait"
              /\ old' = "ledger"
              /\ UNCHANGED <<child, toChild, toOld, oldAccept, childAccept, oldReading,
                             childReading, consumed, inputFrozen, oldExpired, childExpired,
                             ctlClosed, inputLost, ledgerWaited, reply>>
CallerCancel == /\ old = "ledgerWait"     \* handoff.go:239-240
                /\ old' = "rbUnfreeze"
                /\ UNCHANGED <<child, toChild, toOld, oldAccept, childAccept, oldReading,
                               childReading, consumed, inputFrozen, oldExpired, childExpired,
                               ctlClosed, inputLost, ledgerWaited, reply>>

\* handoff.go:266 PauseHandoffContext stops the PTY pumps; on error it
\* resumes them itself (runtime/handoff.go:86-92).
Pause == /\ old = "ledger"
         /\ old' = "paused" /\ oldReading' = FALSE
         /\ UNCHANGED <<child, toChild, toOld, oldAccept, childAccept,
                        childReading, consumed, inputFrozen, oldExpired, childExpired,
                        ctlClosed, inputLost, ledgerWaited, reply>>
PauseFail == /\ old = "ledger"
             /\ old' = "rbUnfreeze"
             /\ UNCHANGED <<child, toChild, toOld, oldAccept, childAccept, oldReading,
                            childReading, consumed, inputFrozen, oldExpired, childExpired,
                            ctlClosed, inputLost, ledgerWaited, reply>>

\* handoff.go:318-334 starts the importer (listeners and PTYs are inherited
\* but not yet used).  A failed start rolls back.
Spawn == /\ old = "paused"
         /\ \/ /\ ~oldExpired
               /\ old' = "spawned" /\ child' = "hello"
            \/ /\ old' = "rbResume" /\ UNCHANGED child
         /\ UNCHANGED <<toChild, toOld, oldAccept, childAccept, oldReading,
                        childReading, consumed, inputFrozen, oldExpired, childExpired,
                        ctlClosed, inputLost, ledgerWaited, reply>>

\* Failure of an old-side await or send after the child exists.  After the
\* listeners were closed, restartListeners runs first (handoff.go:388, :392,
\* :396); the kill happens later in the deferred function (:335-340).
OldFail(restart) ==
    /\ old' = "rbKill"
    /\ oldAccept' = (oldAccept \/ restart)
    /\ UNCHANGED <<child, toChild, toOld, childAccept, oldReading, childReading,
                   consumed, inputFrozen, oldExpired, childExpired, ctlClosed,
                   inputLost, ledgerWaited, reply>>

\* handoff.go:341-347 reads the importer's identity.
RecvIdentity == /\ old = "spawned"
                /\ \/ /\ ~oldExpired /\ toOld # <<>> /\ Head(toOld) = "identity"
                      /\ old' = "gotIdentity" /\ toOld' = Tail(toOld)
                      /\ UNCHANGED <<child, toChild, oldAccept, childAccept, oldReading,
                                     childReading, consumed, inputFrozen, oldExpired,
                                     childExpired, ctlClosed, inputLost, ledgerWaited, reply>>
                   \/ /\ oldExpired \/ OldEOF
                      /\ OldFail(FALSE)

\* handoff.go:348-364 sends the state.
SendState == /\ old = "gotIdentity"
             /\ \/ /\ ~oldExpired /\ child # "dead"
                   /\ old' = "stateSent" /\ toChild' = Append(toChild, "state")
                   /\ UNCHANGED <<child, toOld, oldAccept, childAccept, oldReading,
                                  childReading, consumed, inputFrozen, oldExpired,
                                  childExpired, ctlClosed, inputLost, ledgerWaited, reply>>
                \/ /\ oldExpired \/ child = "dead"
                   /\ OldFail(FALSE)

\* handoff.go:365-371 waits for "ready".
RecvReady == /\ old = "stateSent"
             /\ \/ /\ ~oldExpired /\ toOld # <<>> /\ Head(toOld) = "ready"
                   /\ old' = "readyRecv" /\ toOld' = Tail(toOld)
                   /\ UNCHANGED <<child, toChild, oldAccept, childAccept, oldReading,
                                  childReading, consumed, inputFrozen, oldExpired,
                                  childExpired, ctlClosed, inputLost, ledgerWaited, reply>>
                \/ /\ \/ oldExpired \/ OldEOF
                      \/ toOld # <<>> /\ Head(toOld) = "error"
                   /\ OldFail(FALSE)

\* handoff.go:373-376 stops accepting on the old listeners.
CloseLn == /\ old = "readyRecv"
           /\ old' = "lnClosed" /\ oldAccept' = FALSE
           /\ UNCHANGED <<child, toChild, toOld, childAccept, oldReading,
                          childReading, consumed, inputFrozen, oldExpired, childExpired,
                          ctlClosed, inputLost, ledgerWaited, reply>>

\* handoff.go:387-390 sends "commit".
SendCommit == /\ old = "lnClosed"
              /\ \/ /\ ~oldExpired /\ child # "dead"
                    /\ old' = "commitSent" /\ toChild' = Append(toChild, "commit")
                    /\ UNCHANGED <<child, toOld, oldAccept, childAccept, oldReading,
                                   childReading, consumed, inputFrozen, oldExpired,
                                   childExpired, ctlClosed, inputLost, ledgerWaited, reply>>
                 \/ /\ oldExpired \/ child = "dead"
                    /\ OldFail(TRUE)

\* handoff.go:391-401 waits for "running"; after it the transfer is final.
RecvRunning == /\ old = "commitSent"
               /\ \/ /\ ~oldExpired /\ toOld # <<>> /\ Head(toOld) = "running"
                     /\ old' = "committed" /\ toOld' = Tail(toOld)
                     /\ UNCHANGED <<child, toChild, oldAccept, childAccept, oldReading,
                                    childReading, consumed, inputFrozen, oldExpired,
                                    childExpired, ctlClosed, inputLost, ledgerWaited, reply>>
                  \/ /\ oldExpired \/ OldEOF
                     /\ OldFail(TRUE)

\* handoff.go:402-409 hands over MailInputTimes and PendingInputs.  The
\* Encode error is ignored; with the deadline passed the bytes are lost.
SendFinal == /\ old = "committed"
             /\ old' = "finalSent"
             /\ IF ~oldExpired \/ FixFinalDeadline
                   THEN /\ toChild' = Append(toChild, "final") /\ UNCHANGED inputLost
                   ELSE /\ inputLost' = TRUE /\ UNCHANGED toChild
             /\ UNCHANGED <<child, toOld, oldAccept, childAccept, oldReading,
                            childReading, consumed, inputFrozen, oldExpired, childExpired,
                            ctlClosed, ledgerWaited, reply>>

\* handoff.go:410-416 ReleaseHandoff + RetireHandoff; returning from
\* transferHandoff closes the control socket (deferred close, :304).
Retire == /\ old = "finalSent"
          /\ old' = "retired" /\ ctlClosed' = TRUE
          /\ UNCHANGED <<child, toChild, toOld, oldAccept, childAccept, oldReading,
                         childReading, consumed, inputFrozen, oldExpired, childExpired,
                         inputLost, ledgerWaited, reply>>

\* handoff.go:229-234 flushClosedClients, then the ok reply is written.
ReplyOk == /\ old = "retired"
           /\ old' = "replied" /\ reply' = "ok"
           /\ UNCHANGED <<child, toChild, toOld, oldAccept, childAccept, oldReading,
                          childReading, consumed, inputFrozen, oldExpired, childExpired,
                          ctlClosed, inputLost, ledgerWaited>>

\* server.go:832-835 then cleanup (:870-876) waits <= 500 ms for API replies.
OldExit == /\ \/ old = "replied"
              \/ old = "retired" /\ ~FixExitWaitsReply
           /\ old' = "exited"
           /\ UNCHANGED <<child, toChild, toOld, oldAccept, childAccept, oldReading,
                          childReading, consumed, inputFrozen, oldExpired, childExpired,
                          ctlClosed, inputLost, ledgerWaited, reply>>

\* Rollback: deferred kill and wait (handoff.go:335-340), then the deferred
\* control close (:304).
RbKill == /\ old = "rbKill"
          /\ old' = "rbResume"
          /\ child' = "dead" /\ childAccept' = FALSE /\ childReading' = FALSE
          /\ ctlClosed' = TRUE
          /\ UNCHANGED <<toChild, toOld, oldAccept, oldReading, consumed, inputFrozen,
                         oldExpired, childExpired, inputLost, ledgerWaited, reply>>
\* handoff.go:272-281 RestoreGuardState + ResumeHandoff.
RbResume == /\ old = "rbResume"
            /\ old' = "rbUnfreeze" /\ oldReading' = TRUE
            /\ UNCHANGED <<child, toChild, toOld, oldAccept, childAccept,
                           childReading, consumed, inputFrozen, oldExpired, childExpired,
                           ctlClosed, inputLost, ledgerWaited, reply>>
\* handoff.go:193-198 restart job monitors, :176-180 unfreeze input.
RbUnfreeze == /\ old = "rbUnfreeze"
              /\ old' = "rbReply" /\ inputFrozen' = FALSE
              /\ UNCHANGED <<child, toChild, toOld, oldAccept, childAccept, oldReading,
                             childReading, consumed, oldExpired, childExpired,
                             ctlClosed, inputLost, ledgerWaited, reply>>
\* handoff_failed reply (handoff.go:187, :227, :232, :240).
RbReply == /\ old = "rbReply"
           /\ old' = "rolledBack" /\ reply' = "fail"
           /\ UNCHANGED <<child, toChild, toOld, oldAccept, childAccept, oldReading,
                          childReading, consumed, inputFrozen, oldExpired, childExpired,
                          ctlClosed, inputLost, ledgerWaited>>

\* The transfer deadline passes (handoff.go:223 handoffTransferWait).
OldExpire == /\ old \in TransferStages /\ ~oldExpired
             /\ oldExpired' = TRUE
             /\ UNCHANGED <<old, child, toChild, toOld, oldAccept, childAccept, oldReading,
                            childReading, consumed, inputFrozen, childExpired,
                            ctlClosed, inputLost, ledgerWaited, reply>>

OldStep == \/ Freeze \/ DrainOk \/ DrainTimeout \/ LedgerBusy \/ LedgerIdle
           \/ Pause \/ PauseFail \/ Spawn \/ RecvIdentity \/ SendState
           \/ RecvReady \/ CloseLn \/ SendCommit \/ RecvRunning \/ SendFinal
           \/ Retire \/ ReplyOk \/ OldExit
           \/ RbKill \/ RbResume \/ RbUnfreeze \/ RbReply

-----------------------------------------------------------------------------
(* Importer                                                                *)

ChildDies == /\ child' = "dead" /\ childAccept' = FALSE /\ childReading' = FALSE

\* RunHandoffImport:110 sends the identity first.
ChildHello == /\ child = "hello"
              /\ \/ /\ ~childExpired
                    /\ child' = "awaitState" /\ toOld' = Append(toOld, "identity")
                    /\ UNCHANGED <<childAccept, childReading>>
                 \/ /\ childExpired /\ ChildDies /\ UNCHANGED toOld
              /\ UNCHANGED <<old, toChild, oldAccept, oldReading, consumed, inputFrozen,
                             oldExpired, childExpired, ctlClosed, inputLost,
                             ledgerWaited, reply>>

\* RunHandoffImport:114-124 and restoreLive:437-467.  Validation or import
\* errors send "error" (:118) or just exit (server.go:750-754).
ChildRecvState == /\ child = "awaitState"
                  /\ \/ /\ ~childExpired /\ toChild # <<>> /\ Head(toChild) = "state"
                        /\ toChild' = Tail(toChild)
                        /\ \/ /\ child' = "restored" /\ UNCHANGED <<toOld, childAccept, childReading>>
                           \/ /\ toOld' = Append(toOld, "error") /\ ChildDies
                     \/ /\ childExpired \/ (ctlClosed /\ toChild = <<>>)
                        /\ ChildDies /\ UNCHANGED <<toChild, toOld>>
                  /\ UNCHANGED <<old, oldAccept, oldReading, consumed, inputFrozen,
                                 oldExpired, childExpired, ctlClosed, inputLost,
                                 ledgerWaited, reply>>

\* restoreLive:468 sends "ready".
ChildReady == /\ child = "restored"
              /\ \/ /\ ~childExpired
                    /\ child' = "awaitCommit" /\ toOld' = Append(toOld, "ready")
                    /\ UNCHANGED <<childAccept, childReading>>
                 \/ /\ childExpired /\ ChildDies /\ UNCHANGED toOld
              /\ UNCHANGED <<old, toChild, oldAccept, oldReading, consumed, inputFrozen,
                             oldExpired, childExpired, ctlClosed, inputLost,
                             ledgerWaited, reply>>

\* restoreLive:471-481: on "commit", RebindGuardSocket (may fail, then the
\* importer exits, server.go:750-754) and StartImported starts the PTY pumps.
ChildRecvCommit == /\ child = "awaitCommit"
                   /\ \/ /\ ~childExpired /\ toChild # <<>> /\ Head(toChild) = "commit"
                         /\ toChild' = Tail(toChild)
                         /\ \/ /\ child' = "started"
                               /\ IF FixPumpAfterFinal
                                     THEN UNCHANGED <<childReading, consumed>>
                                     ELSE childReading' = TRUE /\ consumed' = TRUE
                               /\ UNCHANGED childAccept
                            \/ /\ ChildDies /\ UNCHANGED consumed
                      \/ /\ childExpired \/ (ctlClosed /\ toChild = <<>>)
                         /\ ChildDies /\ UNCHANGED <<toChild, consumed>>
                   /\ UNCHANGED <<old, toOld, oldAccept, oldReading, inputFrozen,
                                  oldExpired, childExpired, ctlClosed, inputLost,
                                  ledgerWaited, reply>>

\* server.go:782 sends "running" (the 30 s write deadline of :108 still
\* applies).  On error (:783-785) the importer releases its panes and
\* retires its app loop, but then still reaches apiLoop (:824) before
\* cleanup closes the listeners (:868).
ChildSendRunning == /\ child = "started"
                    /\ \/ /\ ~childExpired
                          /\ child' = "awaitFinal" /\ toOld' = Append(toOld, "running")
                          /\ UNCHANGED <<childAccept, childReading>>
                       \/ /\ childExpired
                          /\ IF FixChildExitOnRunningFail
                                THEN ChildDies
                                ELSE /\ child' = "encodeFailed" /\ childReading' = FALSE
                                     /\ UNCHANGED childAccept
                          /\ UNCHANGED toOld
                    /\ UNCHANGED <<old, toChild, oldAccept, oldReading, consumed, inputFrozen,
                                   oldExpired, childExpired, ctlClosed, inputLost,
                                   ledgerWaited, reply>>
ChildApiAfterFail == /\ child = "encodeFailed"          \* server.go:824-825
                     /\ child' = "retiring" /\ childAccept' = TRUE
                     /\ UNCHANGED <<old, toChild, toOld, oldAccept, oldReading, childReading,
                                    consumed, inputFrozen, oldExpired, childExpired,
                                    ctlClosed, inputLost, ledgerWaited, reply>>
ChildCleanup == /\ child = "retiring"                   \* server.go:832-835, :868
                /\ ChildDies
                /\ UNCHANGED <<old, toChild, toOld, oldAccept, oldReading, consumed,
                               inputFrozen, oldExpired, childExpired, ctlClosed,
                               inputLost, ledgerWaited, reply>>

\* server.go:786-797 waits up to 2 min for mail_input_times; an error or EOF
\* is ignored (:787-788) and the importer carries on.
ChildRecvFinal == /\ child = "awaitFinal"
                  /\ \/ /\ toChild # <<>> /\ Head(toChild) = "final"
                        /\ toChild' = Tail(toChild)
                     \/ /\ ctlClosed /\ toChild = <<>>
                        /\ UNCHANGED toChild
                  /\ child' = "resumed"
                  /\ IF FixPumpAfterFinal
                        THEN childReading' = TRUE /\ consumed' = TRUE
                        ELSE UNCHANGED <<childReading, consumed>>
                  /\ UNCHANGED <<old, toOld, oldAccept, childAccept, oldReading, inputFrozen,
                                 oldExpired, childExpired, ctlClosed, inputLost,
                                 ledgerWaited, reply>>
ChildServe == /\ child = "resumed"                      \* server.go:824-825
              /\ child' = "serving" /\ childAccept' = TRUE
              /\ UNCHANGED <<old, toChild, toOld, oldAccept, oldReading, childReading,
                             consumed, inputFrozen, oldExpired, childExpired,
                             ctlClosed, inputLost, ledgerWaited, reply>>

\* The importer's own deadline (handoff.go:108); it starts after the old one.
ChildExpire == /\ oldExpired /\ ~childExpired
               /\ child \in {"hello", "awaitState", "restored", "awaitCommit", "started"}
               /\ childExpired' = TRUE
               /\ UNCHANGED <<old, child, toChild, toOld, oldAccept, childAccept,
                              oldReading, childReading, consumed, inputFrozen,
                              oldExpired, ctlClosed, inputLost, ledgerWaited, reply>>

ChildStep == \/ ChildHello \/ ChildRecvState \/ ChildReady \/ ChildRecvCommit
             \/ ChildSendRunning \/ ChildApiAfterFail \/ ChildCleanup
             \/ ChildRecvFinal \/ ChildServe

Next == OldStep \/ CallerCancel \/ OldExpire \/ ChildStep \/ ChildExpire

\* Time passes (deadlines fire) and both processes keep running.  The
\* ledger wait and the caller's cancel are not forced.
Spec == /\ Init /\ [][Next]_vars
        /\ WF_vars(OldStep) /\ WF_vars(ChildStep)
        /\ WF_vars(OldExpire) /\ WF_vars(ChildExpire)

-----------------------------------------------------------------------------
TypeOK == /\ old \in OldStates
          /\ child \in ChildStates
          /\ toChild \in Seq(Msgs) /\ Len(toChild) <= 3
          /\ toOld \in Seq(Msgs) /\ Len(toOld) <= 3
          /\ reply \in {"none", "ok", "fail"}
          /\ {oldAccept, childAccept, oldReading, childReading, consumed, inputFrozen,
              oldExpired, childExpired, ctlClosed, inputLost, ledgerWaited} \subseteq BOOLEAN

\* At most one process accepts API/display connections.
AtMostOneAcceptor == ~(oldAccept /\ childAccept)
\* At most one process reads the pane PTYs.
AtMostOnePtyReader == ~(oldReading /\ childReading)
\* A rollback leaves the old server whole: importer stopped, input unfrozen.
RollbackSafe == old = "rolledBack" =>
                    /\ child \in {"none", "dead"}
                    /\ ~childAccept /\ ~childReading
                    /\ oldAccept /\ oldReading /\ ~inputFrozen
\* Output read by a killed importer never reaches the old server's screen.
RollbackKeepsOutput == old = "rolledBack" => ~consumed
\* Bytes the old server accepted for a pane reach the importer.
PendingInputsHandedOver == ~inputLost
\* Once the old server retired, the importer is alive and taking over.
RetiredImpliesChildAlive == old \in {"retired", "replied", "exited"} =>
                                child \in {"awaitFinal", "resumed", "serving"}
\* A successful handoff is reported as ok to its caller.
OkReplyDelivered == old = "exited" => reply = "ok"

\* Liveness: the handoff finishes, and then exactly one process serves.
Terminates == <>(old \in {"exited", "rolledBack"})
OneServerEventually == <>[](oldAccept # childAccept)
=============================================================================
