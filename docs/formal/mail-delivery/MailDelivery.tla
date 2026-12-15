---------------------------- MODULE MailDelivery ----------------------------
(***************************************************************************)
(* Mailbox delivery of `ikesu send` mail (room "default") and `ikesu run`  *)
(* completion notices (room "jobs") into agent panes, including the inbox  *)
(* pull, the PTY write acknowledgement, live handoff, orderly restart and  *)
(* crash.  Line numbers refer to HEAD 5b46c135.                             *)
(*                                                                         *)
(* One server runs at a time ("srv1", then at most one transition to       *)
(* "srv2").  The retiring process keeps only its pending acknowledgement   *)
(* goroutines (oldAcks) and its store handle (oldStore).                   *)
(*                                                                         *)
(* Fix flags (FALSE = current code):                                       *)
(*  FixForeground     B1/B2: stage and write mail (both rooms) only while  *)
(*                    the pane's foreground process is an agent.           *)
(*  FixAckBeforeClose B5: shutdown waits for mailAckWG before closing the  *)
(*                    store (server.go:885-886 closes it without waiting). *)
(*  FixHandoffAck     B5 (handoff): the handoff result carries the IDs of  *)
(*                    every accepted-but-unacknowledged write; the         *)
(*                    importer keeps them in flight and acknowledges them   *)
(*                    when its own PTY writer has written them.             *)
(*  FixFailGone       B7: the sweep fails queued default mail whose pane   *)
(*                    is gone, as it already does for jobs notices.         *)
(***************************************************************************)
EXTENDS Naturals, Sequences, FiniteSets

CONSTANTS NPanes,            \* panes 1..NPanes
          NMsgs,             \* messages 1..NMsgs, sent in this order
          JobMsgs,           \* the messages that are `ikesu run` notices (room jobs)
          MaxGen,            \* pane generations 1..MaxGen (pane id reuse)
          Transitions,       \* subset of {"handoff", "restart", "crash"}
          AgentChurn,        \* agents may start, exit and report
          AllowClose,        \* panes may close and be reused
          AllowInbox,        \* `ikesu inbox` pulls
          FixForeground, FixAckBeforeClose, FixHandoffAck, FixFailGone

Panes == 1..NPanes
Msgs == 1..NMsgs
Room(m) == IF m \in JobMsgs THEN "jobs" ELSE "default"
Range(s) == {s[i] : i \in DOMAIN s}

VARIABLES
    db, dest, nextMsg,                 \* dispatches rows
    alive, gen, fg, reported,          \* panes
    inFlight, jobInFlight, epoch, snap, workerQ, ptyBuf, acking,  \* running server memory
    oldAcks, oldStore, phase,          \* retiring server and transition
    count, acc, toShell, badTarget, fifoBroken, staleApply, crashed  \* history

msgVars  == <<db, dest, nextMsg>>
paneVars == <<alive, gen, fg, reported>>
srvVars  == <<inFlight, jobInFlight, epoch, snap, workerQ, ptyBuf, acking>>
oldVars  == <<oldAcks, oldStore, phase>>
histVars == <<count, acc, toShell, badTarget, fifoBroken, staleApply, crashed>>
vars == <<msgVars, paneVars, srvVars, oldVars, histVars>>

NoSnap == [valid |-> FALSE, epoch |-> 0, gen |-> 0, regular |-> {}, jobs |-> {}]

\* A staged write (mailWrite): one default message, or one jobs batch.
\* self = this server acknowledges it when its PTY writer writes it.
Write(ids, p, g, r) == [ids |-> ids, pane |-> p, gen |-> g, room |-> r, self |-> TRUE]

RECURSIVE SortSeq(_)
SortSeq(S) == IF S = {} THEN <<>>
              ELSE LET mn == CHOOSE x \in S : \A y \in S : x <= y
                   IN <<mn>> \o SortSeq(S \ {mn})

DestPane(m) == dest[m][1]

\* tui/views.go:45-62 and :358: a report overrides detection; a pane whose
\* foreground is a shell and that has no report is "unknown".  The report
\* survives the agent's exit (views.go:652 clears only working/blocked).
Status(p) == IF reported[p] # "none" THEN reported[p]
             ELSE IF fg[p] = "agent" THEN "idle" ELSE "unknown"
CanSubmit(s) == s = "idle"                         \* mail.go:934-936
IsAgentPane(p) == reported[p] # "none" \/ fg[p] = "agent"   \* mail.go:384-392

Running == phase \in {"srv1", "srv2"}

Init ==
    /\ db = [m \in Msgs |-> "none"]
    /\ dest = [m \in Msgs |-> <<0, 0>>]
    /\ nextMsg = 1
    /\ alive = [p \in Panes |-> TRUE]
    /\ gen = [p \in Panes |-> 1]
    /\ fg \in [Panes -> {"agent", "shell"}]
    /\ reported = [p \in Panes |-> "none"]
    /\ inFlight = {} /\ jobInFlight = {}
    /\ epoch = [p \in Panes |-> 0]
    /\ snap = [p \in Panes |-> NoSnap]
    /\ workerQ = [p \in Panes |-> <<>>]
    /\ ptyBuf = [p \in Panes |-> <<>>]
    /\ acking = {}
    /\ oldAcks = {} /\ oldStore = TRUE /\ phase = "srv1"
    /\ count = [m \in Msgs |-> 0]
    /\ acc = {}
    /\ toShell = FALSE /\ badTarget = FALSE /\ fifoBroken = FALSE
    /\ staleApply = FALSE /\ crashed = FALSE

(***************************************************************************)
(* Senders                                                                 *)
(***************************************************************************)
\* mail.go:486-530 prepareMsgSend: the target must resolve to an agent pane
\* (resolveTarget agentOnly, mail.go:439-449); the row keeps pane + generation.
SendMail ==
    /\ Running /\ nextMsg <= NMsgs /\ nextMsg \notin JobMsgs
    /\ \E p \in Panes :
          /\ alive[p] /\ IsAgentPane(p)
          /\ db' = [db EXCEPT ![nextMsg] = "queued"]
          /\ dest' = [dest EXCEPT ![nextMsg] = <<p, gen[p]>>]
    /\ nextMsg' = nextMsg + 1
    /\ UNCHANGED <<paneVars, srvVars, oldVars, histVars>>

\* dispatch/job_completion.go:7-47 CompleteJob: the notice row goes to the
\* caller pane with the command's pane generation, agent or not.
SendJob ==
    /\ Running /\ nextMsg <= NMsgs /\ nextMsg \in JobMsgs
    /\ \E p \in Panes :
          /\ alive[p]
          /\ db' = [db EXCEPT ![nextMsg] = "queued"]
          /\ dest' = [dest EXCEPT ![nextMsg] = <<p, gen[p]>>]
    /\ nextMsg' = nextMsg + 1
    /\ UNCHANGED <<paneVars, srvVars, oldVars, histVars>>

(***************************************************************************)
(* Panes                                                                   *)
(***************************************************************************)
\* The agent exits back to the shell; the report stays (views.go:652).
AgentExit(p) ==
    /\ AgentChurn /\ Running /\ alive[p] /\ fg[p] = "agent"
    /\ fg' = [fg EXCEPT ![p] = "shell"]
    /\ UNCHANGED <<msgVars, alive, gen, reported, srvVars, oldVars, histVars>>

AgentStart(p) ==
    /\ AgentChurn /\ Running /\ alive[p] /\ fg[p] = "shell"
    /\ fg' = [fg EXCEPT ![p] = "agent"]
    /\ UNCHANGED <<msgVars, alive, gen, reported, srvVars, oldVars, histVars>>

\* `ikesu pane report-agent` from the agent's hook (handlers_pane.go:430-438).
Report(p, s) ==
    /\ AgentChurn /\ Running /\ alive[p] /\ fg[p] = "agent" /\ reported[p] # s
    /\ reported' = [reported EXCEPT ![p] = s]
    /\ UNCHANGED <<msgVars, alive, gen, fg, srvVars, oldVars, histVars>>

\* The pane closes.  Bytes its PTY writer still held are never written:
\* completeMailWrite's not-written path (mail.go:236-238) fails jobs notices
\* of a pane that no longer resolves (failMissingJobWrite, mail.go:987-1001)
\* and releases the in-flight marks (mailDone, mail.go:274-287).
ClosePane(p) ==
    /\ AllowClose /\ Running /\ alive[p]
    /\ LET own  == {i \in DOMAIN ptyBuf[p] : ptyBuf[p][i].self}
           ids  == UNION {ptyBuf[p][i].ids : i \in own}
           jobs == UNION {ptyBuf[p][i].ids : i \in {j \in own : ptyBuf[p][j].room = "jobs"}}
       IN /\ db' = [m \in Msgs |-> IF m \in jobs /\ db[m] = "queued" THEN "failed" ELSE db[m]]
          /\ inFlight' = inFlight \ ids
          /\ jobInFlight' = IF jobs # {} THEN jobInFlight \ {p} ELSE jobInFlight
          /\ epoch' = IF own # {} THEN [epoch EXCEPT ![p] = @ + 1] ELSE epoch
    /\ alive' = [alive EXCEPT ![p] = FALSE]
    /\ fg' = [fg EXCEPT ![p] = "shell"]
    /\ reported' = [reported EXCEPT ![p] = "none"]
    /\ ptyBuf' = [ptyBuf EXCEPT ![p] = <<>>]
    /\ UNCHANGED <<dest, nextMsg, gen, snap, workerQ, acking, oldVars, histVars>>

\* A new pane takes the id with a new generation, unless a queued message
\* reserves the id (dispatch/pane_reservations.go:10-35).
ReusePane(p) ==
    /\ AllowClose /\ Running /\ ~alive[p] /\ gen[p] < MaxGen
    /\ ~\E m \in Msgs : db[m] = "queued" /\ DestPane(m) = p
    /\ alive' = [alive EXCEPT ![p] = TRUE]
    /\ gen' = [gen EXCEPT ![p] = @ + 1]
    /\ fg' = [fg EXCEPT ![p] = "shell"]
    /\ reported' = [reported EXCEPT ![p] = "none"]
    /\ UNCHANGED <<msgVars, srvVars, oldVars, histVars>>

(***************************************************************************)
(* Running server                                                          *)
(***************************************************************************)
\* requestPaneMail captures owner+generation on the app loop (mail.go:690-705);
\* readPaneMail reads the epoch and the queued rows off the loop (mail.go:906-932).
ReadSnapshot(p) ==
    /\ Running /\ alive[p] /\ ~snap[p].valid
    /\ \E m \in Msgs : db[m] = "queued" /\ DestPane(m) = p
    /\ snap' = [snap EXCEPT ![p] =
                 [valid |-> TRUE, epoch |-> epoch[p], gen |-> gen[p],
                  regular |-> {m \in Msgs : db[m] = "queued" /\ DestPane(m) = p /\ Room(m) = "default"},
                  jobs |-> {m \in Msgs : db[m] = "queued" /\ DestPane(m) = p /\ Room(m) = "jobs"}]]
    /\ UNCHANGED <<msgVars, paneVars, inFlight, jobInFlight, epoch, workerQ, ptyBuf, acking, oldVars, histVars>>

\* applyPaneMailSnapshot on the app loop (mail.go:849-903), with
\* enqueueMailAtEpoch (mail.go:305-344): a changed epoch makes the snapshot
\* stale; messages already in flight are skipped; a jobs batch is staged only
\* when no batch for the pane is in flight.  The default room needs an
\* idle/working/done status (:853-854); jobs only "not blocked" (:879).
Apply(p) ==
    /\ Running /\ snap[p].valid
    /\ LET s   == snap[p]
           st  == Status(p)
           ok  == alive[p] /\ gen[p] = s.gen /\ epoch[p] = s.epoch
           fgOK == ~FixForeground \/ fg[p] = "agent"
           R   == IF ok /\ CanSubmit(st) /\ fgOK
                  THEN {m \in s.regular : dest[m][2] = s.gen /\ m \notin inFlight} ELSE {}
           J   == IF ok /\ st # "blocked" /\ fgOK /\ p \notin jobInFlight
                  THEN {m \in s.jobs : dest[m][2] = s.gen} ELSE {}
           Rs  == SortSeq(R)
           Rw  == [i \in 1..Len(Rs) |-> Write({Rs[i]}, p, s.gen, "default")]
           Jw  == IF J # {} THEN <<Write(J, p, s.gen, "jobs")>> ELSE <<>>
       IN /\ workerQ' = [workerQ EXCEPT ![p] = @ \o Rw \o Jw]
          /\ inFlight' = inFlight \cup R \cup J
          /\ jobInFlight' = IF J # {} THEN jobInFlight \cup {p} ELSE jobInFlight
          /\ staleApply' = (staleApply \/ (R # {} /\ fg[p] = "shell"))
    /\ snap' = [snap EXCEPT ![p] = NoSnap]
    /\ UNCHANGED <<msgVars, paneVars, epoch, ptyBuf, acking, oldVars,
                   count, acc, toShell, badTarget, fifoBroken, crashed>>

\* mailDone (mail.go:274-287).
MailDone(w) ==
    /\ inFlight' = inFlight \ w.ids
    /\ jobInFlight' = IF w.room = "jobs" THEN jobInFlight \ {w.pane} ELSE jobInFlight
    /\ epoch' = [epoch EXCEPT ![w.pane] = @ + 1]

\* An earlier default message for the same destination is still queued and
\* was never handed to a PTY writer.
SkipsEarlier(w) ==
    \E m \in w.ids : \E m2 \in Msgs :
        /\ m2 < m /\ Room(m2) = "default" /\ dest[m2] = dest[m]
        /\ db[m2] = "queued" /\ m2 \notin acc

\* mailWorker hands each staged write to deliverMailWrite (mail.go:108-118,
\* 172-216).  A missing or replaced pane is an error: jobs notices of a pane
\* that no longer resolves fail (mail.go:102-106, 987-1001).  Otherwise the
\* PTY writer accepts the bytes (p.WriteMail, :204) and an acknowledgement
\* goroutine starts (:213-214).  The current code checks neither status nor
\* foreground here; FixForeground waits for an agent in the foreground.
WorkerDeliver(p) ==
    /\ Running /\ workerQ[p] # <<>>
    /\ LET w == Head(workerQ[p])
           missing == ~alive[p] \/ gen[p] # w.gen
       IN \/ /\ missing
             /\ db' = IF w.room = "jobs" /\ ~alive[p]
                      THEN [m \in Msgs |-> IF m \in w.ids /\ db[m] = "queued" THEN "failed" ELSE db[m]]
                      ELSE db
             /\ MailDone(w)
             /\ workerQ' = [workerQ EXCEPT ![p] = Tail(@)]
             /\ UNCHANGED <<dest, nextMsg, paneVars, snap, ptyBuf, acking, oldVars, histVars>>
          \/ /\ ~missing
             /\ ~FixForeground \/ fg[p] = "agent"
             /\ ptyBuf' = [ptyBuf EXCEPT ![p] = Append(@, w)]
             /\ workerQ' = [workerQ EXCEPT ![p] = Tail(@)]
             /\ acc' = acc \cup w.ids
             /\ toShell' = (toShell \/ fg[p] # "agent")
             /\ fifoBroken' = (fifoBroken \/ (w.room = "default" /\ SkipsEarlier(w)))
             /\ UNCHANGED <<msgVars, paneVars, inFlight, jobInFlight, epoch, snap, acking, oldVars,
                            count, badTarget, staleApply, crashed>>

\* The pane's PTY writer writes the bytes (runtime/pty_writer.go); `done`
\* then wakes completeMailWrite (mail.go:218-219).
PtyFlush(p) ==
    /\ Running /\ alive[p] /\ ptyBuf[p] # <<>>
    /\ LET w == Head(ptyBuf[p])
       IN /\ count' = [m \in Msgs |-> IF m \in w.ids THEN count[m] + 1 ELSE count[m]]
          /\ badTarget' = (badTarget \/ gen[p] # w.gen)
          /\ acking' = IF w.self THEN acking \cup {w} ELSE acking
    /\ ptyBuf' = [ptyBuf EXCEPT ![p] = Tail(@)]
    /\ UNCHANGED <<msgVars, paneVars, inFlight, jobInFlight, epoch, snap, workerQ, oldVars,
                   acc, toShell, fifoBroken, staleApply, crashed>>

\* completeMailWrite marks the rows delivered (only rows still queued,
\* dispatch/store.go:833-860) and releases the in-flight marks (mail.go:218-234).
Ack(w) ==
    /\ Running /\ w \in acking
    /\ db' = [m \in Msgs |-> IF m \in w.ids /\ db[m] = "queued" THEN "delivered" ELSE db[m]]
    /\ MailDone(w)
    /\ acking' = acking \ {w}
    /\ UNCHANGED <<dest, nextMsg, paneVars, snap, workerQ, ptyBuf, oldVars, histVars>>

\* msgInbox (mail.go:555-593, dispatch/store.go:583-): queued rows of one room
\* for the pane's current generation, minus those in flight, become delivered
\* in the same transaction; the epoch advances.
InboxPull(p, r) ==
    /\ AllowInbox /\ Running /\ alive[p]
    /\ LET M == {m \in Msgs : db[m] = "queued" /\ Room(m) = r /\ dest[m] = <<p, gen[p]>> /\ m \notin inFlight}
       IN /\ M # {}
          /\ db' = [m \in Msgs |-> IF m \in M THEN "delivered" ELSE db[m]]
          /\ count' = [m \in Msgs |-> IF m \in M THEN count[m] + 1 ELSE count[m]]
    /\ epoch' = [epoch EXCEPT ![p] = @ + 1]
    /\ UNCHANGED <<dest, nextMsg, paneVars, inFlight, jobInFlight, snap, workerQ, ptyBuf, acking, oldVars,
                   acc, toShell, badTarget, fifoBroken, staleApply, crashed>>

\* readMailSweep (mail.go:815-845) and readPendingPaneMail (mail.go:794-799)
\* fail queued jobs notices whose pane no longer resolves.  Default mail is
\* never failed (B7); FixFailGone fails it too.
GoneQueued(m) == db[m] = "queued" /\ ~alive[DestPane(m)]
Sweep ==
    /\ Running
    /\ LET G == {m \in Msgs : GoneQueued(m) /\ (Room(m) = "jobs" \/ FixFailGone)}
       IN /\ G # {}
          /\ db' = [m \in Msgs |-> IF m \in G THEN "failed" ELSE db[m]]
    /\ UNCHANGED <<dest, nextMsg, paneVars, srvVars, oldVars, histVars>>

(***************************************************************************)
(* Transitions to the next server                                          *)
(***************************************************************************)
ResetServer ==
    /\ epoch' = [p \in Panes |-> 0]
    /\ snap' = [p \in Panes |-> NoSnap]
    /\ workerQ' = [p \in Panes |-> <<>>]

\* Live handoff, committed: transferHandoff takes the mailDelivery fence and
\* retries only acknowledgements that already failed (handoff.go:261-265);
\* PTY writers are paused (handoff.go:266); after "running" the accepted,
\* unwritten bytes move to the importer (handoff.go:405-409,
\* runtime/handoff.go:321-345), whose writer writes them first
\* (server.go:792).  Their completeMailWrite sees ErrPTYInputTransferred and
\* counts them delivered (mail.go:220-222) in the retiring process once the
\* fence is released, as do acknowledgement goroutines that were waiting for
\* the fence.  The retiring worker drops staged writes (closing=2,
\* mail.go:175-177).  The importer starts with empty in-flight sets and
\* sweeps all panes (server.go:811-812).
Handoff ==
    /\ "handoff" \in Transitions /\ phase = "srv1"
    /\ LET transferred == UNION {Range(ptyBuf[p]) : p \in Panes}
           carried == acking \cup transferred
       IN /\ oldAcks' = IF FixHandoffAck THEN {} ELSE carried
          /\ acking' = IF FixHandoffAck THEN acking ELSE {}
          /\ inFlight' = IF FixHandoffAck THEN UNION {w.ids : w \in carried} ELSE {}
          /\ jobInFlight' = IF FixHandoffAck THEN {w.pane : w \in {x \in carried : x.room = "jobs"}} ELSE {}
    /\ ptyBuf' = [p \in Panes |-> [i \in DOMAIN ptyBuf[p] |-> [ptyBuf[p][i] EXCEPT !.self = FixHandoffAck]]]
    /\ ResetServer
    /\ phase' = "srv2"
    /\ UNCHANGED <<msgVars, paneVars, oldStore, histVars>>

\* Orderly stop (server.go:842-897): staged writes are dropped, KillAll
\* (:880) kills the panes so held bytes are never written, and the
\* acknowledgement goroutines keep running (mailAckWG is not waited for,
\* server.go:227-229).
Shutdown ==
    /\ "restart" \in Transitions /\ phase = "srv1"
    /\ oldAcks' = acking
    /\ acking' = {} /\ inFlight' = {} /\ jobInFlight' = {}
    /\ ptyBuf' = [p \in Panes |-> <<>>]
    /\ ResetServer
    /\ phase' = "stopping"
    /\ UNCHANGED <<msgVars, paneVars, oldStore, histVars>>

\* Crash: memory is lost; panes are restored from session.json with the same
\* ids and generations, possibly with the agent resumed (server.go:756-759).
Crash ==
    /\ "crash" \in Transitions /\ phase = "srv1"
    /\ acking' = {} /\ inFlight' = {} /\ jobInFlight' = {}
    /\ ptyBuf' = [p \in Panes |-> <<>>]
    /\ ResetServer
    /\ oldAcks' = {} /\ oldStore' = FALSE /\ phase' = "srv2"
    /\ fg' \in [Panes -> {"agent", "shell"}]
    /\ reported' = [p \in Panes |-> "none"]
    /\ crashed' = TRUE
    /\ UNCHANGED <<msgVars, alive, gen, count, acc, toShell, badTarget, fifoBroken, staleApply>>

\* An acknowledgement goroutine of the retiring process (mail.go:218-234).
OldAck(w) ==
    /\ w \in oldAcks /\ oldStore
    /\ db' = [m \in Msgs |-> IF m \in w.ids /\ db[m] = "queued" THEN "delivered" ELSE db[m]]
    /\ oldAcks' = oldAcks \ {w}
    /\ UNCHANGED <<dest, nextMsg, paneVars, srvVars, oldStore, phase, histVars>>

\* The retiring process closes its store (server.go:885-886) and exits;
\* unfinished acknowledgements are lost.  After an orderly stop the next
\* server restores the panes from session.json with the same generations.
OldExit ==
    /\ oldStore /\ phase \in {"stopping", "srv2"}
    /\ FixAckBeforeClose => oldAcks = {}
    /\ oldStore' = FALSE /\ oldAcks' = {}
    /\ IF phase = "stopping"
       THEN /\ phase' = "srv2"
            /\ fg' \in [Panes -> {"agent", "shell"}]
            /\ reported' = [p \in Panes |-> "none"]
       ELSE UNCHANGED <<phase, fg, reported>>
    /\ UNCHANGED <<msgVars, alive, gen, srvVars, histVars>>

Next ==
    \/ SendMail \/ SendJob
    \/ \E p \in Panes :
          \/ AgentExit(p) \/ AgentStart(p) \/ ClosePane(p) \/ ReusePane(p)
          \/ \E s \in {"idle", "blocked"} : Report(p, s)
          \/ ReadSnapshot(p) \/ Apply(p) \/ WorkerDeliver(p) \/ PtyFlush(p)
          \/ \E r \in {"default", "jobs"} : InboxPull(p, r)
    \/ \E w \in acking : Ack(w)
    \/ Sweep
    \/ Handoff \/ Shutdown \/ Crash
    \/ \E w \in oldAcks : OldAck(w)
    \/ OldExit

Spec == Init /\ [][Next]_vars

\* Fairness only for the cleanup the liveness property is about.
FairSpec == Spec /\ WF_vars(Sweep) /\ WF_vars(OldExit) /\ WF_vars(\E w \in oldAcks : OldAck(w))

(***************************************************************************)
(* Properties                                                              *)
(***************************************************************************)
TypeOK ==
    /\ db \in [Msgs -> {"none", "queued", "delivered", "failed"}]
    /\ nextMsg \in 1..(NMsgs + 1)
    /\ alive \in [Panes -> BOOLEAN]
    /\ gen \in [Panes -> 1..MaxGen]
    /\ fg \in [Panes -> {"agent", "shell"}]
    /\ reported \in [Panes -> {"none", "idle", "blocked"}]
    /\ inFlight \subseteq Msgs /\ jobInFlight \subseteq Panes
    /\ phase \in {"srv1", "stopping", "srv2"}
    /\ count \in [Msgs -> 0..3]
    /\ acc \subseteq Msgs

\* Mail is written into a pane, or returned by the inbox, at most once.
\* At-least-once delivery allows a repeat after a crash, so crashes are excused.
NoDup == crashed \/ \A m \in Msgs : count[m] <= 1

\* Bytes are written only into the pane and generation the row names.
NoWrongTarget == ~badTarget

\* The server never hands mail to a pane whose foreground is a shell.
OnlyToAgents == ~toShell

\* Default mail is never staged for a pane whose foreground is a shell (B1).
NoStaleReportApply == ~staleApply

\* Default mail to one destination is written in send order.
FIFO == ~fifoBroken

\* A delivered row was written or pulled, or its bytes still wait in a PTY writer.
InPty(m) == \E p \in Panes : \E i \in DOMAIN ptyBuf[p] : m \in ptyBuf[p][i].ids
DeliveredImpliesWritten == \A m \in Msgs : db[m] = "delivered" => (count[m] >= 1 \/ InPty(m))

\* A queued message whose pane is gone is eventually closed.
GoneFails == \A m \in Msgs : GoneQueued(m) ~> (db[m] # "queued")
=============================================================================
