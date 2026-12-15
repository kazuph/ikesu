------------------------- MODULE EndpointSupervisor -------------------------
(***************************************************************************)
(* One endpoint of the display client (internal/client): the supervisor   *)
(* that starts connection attempts, the per-attempt worker goroutine that *)
(* dials and reads, the per-connection writer, and the main loop that     *)
(* handles the worker's events.                                            *)
(*                                                                         *)
(*   start          machine_connections.go:32-142                          *)
(*   post           machine_connections.go:23-30 (m.events is unbuffered, *)
(*                  machines.go:203; the select may still send after the  *)
(*                  context was cancelled)                                 *)
(*   event handler  machine_connections.go:154-580                         *)
(*   fail/failAt    machine_connections.go:643-669                         *)
(*   retry          machines.go:549-553, retry.go:44-87                    *)
(*   writer         machine_writer.go:13-97                                *)
(*                                                                         *)
(* An attempt number is the "generation".  Every event carries the        *)
(* attempt of the worker that produced it; the handler drops events whose *)
(* attempt differs from e.attempt (:178).                                  *)
(*                                                                         *)
(* Fix flags (both FALSE = the code at HEAD):                              *)
(*   FixFailBumpsAttempt - fail() also increments e.attempt, so late       *)
(*       events of the failed connection no longer match (BUG-C1).         *)
(*   FixNilGuard - the RequestAck reply (:431-435) checks e.connection     *)
(*       before enqueueing (BUG-C2).                                       *)
(***************************************************************************)
EXTENDS Naturals, Sequences, FiniteSets

CONSTANTS MaxStarts,    \* bound on start() calls
          MaxSnaps,     \* bound on snapshots a server sends per connection
          NInputs,      \* bound on keys the user types
          FixFailBumpsAttempt, FixNilGuard

Attempts == 1..(2 * MaxStarts)

VARIABLES attempt,      \* e.attempt
          starts,       \* number of start() calls (model bound)
          conn,         \* e.connection: 0 = nil, else the attempt it belongs to
          cancelled,    \* attempts whose context is cancelled
          wst,          \* worker state per attempt
          out,          \* event the worker is posting, per attempt
          snaps,        \* snapshots read per attempt
          retryArmed,   \* e.retry.next is set
          backoffs,     \* retry.failed calls since the last start()
          active,       \* this endpoint is m.active
          queue,        \* writer queue per connection
          wire,         \* bytes written to each connection's stream
          delivered,    \* inputs the server processed, in order
          typed,        \* inputs typed so far
          staleHandled, \* an event of a cancelled context was handled
          panicked      \* enqueue on a nil connection

vars == <<attempt, starts, conn, cancelled, wst, out, snaps, retryArmed,
          backoffs, active, queue, wire, delivered, typed, staleHandled, panicked>>

Init == /\ attempt = 0 /\ starts = 0 /\ conn = 0
        /\ cancelled = {}
        /\ wst = [a \in Attempts |-> "idle"]
        /\ out = [a \in Attempts |-> "none"]
        /\ snaps = [a \in Attempts |-> 0]
        /\ retryArmed = FALSE /\ backoffs = 0
        /\ active \in BOOLEAN
        /\ queue = [a \in Attempts |-> <<>>]
        /\ wire = [a \in Attempts |-> <<>>]
        /\ delivered = <<>> /\ typed = 0
        /\ staleHandled = FALSE /\ panicked = FALSE

-----------------------------------------------------------------------------
\* start(): cancel the previous context (:39-41), bump the attempt (:44-46),
\* clear the connection and launch the worker (:65-66).  It runs first
\* from machines.go:272-274 and later when retry.due fires (machines.go:549-553).
Start == /\ starts < MaxStarts
         /\ starts = 0 \/ (retryArmed /\ conn = 0)
         /\ attempt' = attempt + 1
         /\ starts' = starts + 1
         /\ cancelled' = IF attempt = 0 THEN cancelled ELSE cancelled \cup {attempt}
         /\ conn' = 0
         /\ wst' = [wst EXCEPT ![attempt + 1] = "dial"]
         /\ retryArmed' = FALSE
         /\ backoffs' = 0
         /\ UNCHANGED <<out, snaps, active, queue, wire, delivered, typed,
                        staleHandled, panicked>>

\* The worker produces its next event.  Dialing ends in a connection event
\* (:101-131) or an error (:78-80, :102-104).  Reading (:132-136) yields a
\* snapshot or, at EOF or after the stream was closed by cancellation
\* (:83-89), an error.
WorkerProduce(a) ==
    /\ out[a] = "none"
    /\ \/ wst[a] = "dial" /\ out' = [out EXCEPT ![a] = "conn"]
       \/ wst[a] = "dial" /\ out' = [out EXCEPT ![a] = "err"]
       \/ /\ wst[a] = "read" /\ a \notin cancelled /\ snaps[a] < MaxSnaps
          /\ out' = [out EXCEPT ![a] = "snap"]
       \/ wst[a] = "read" /\ out' = [out EXCEPT ![a] = "err"]
    /\ snaps' = IF out'[a] = "snap" THEN [snaps EXCEPT ![a] = @ + 1] ELSE snaps
    /\ UNCHANGED <<attempt, starts, conn, cancelled, wst, retryArmed, backoffs,
                   active, queue, wire, delivered, typed, staleHandled, panicked>>

\* post() returns false when it picks ctx.Done (:27-28); the worker returns
\* and its deferred cancel runs (:68, :128).
WorkerDrop(a) ==
    /\ out[a] # "none" /\ a \in cancelled
    /\ out' = [out EXCEPT ![a] = "none"]
    /\ wst' = [wst EXCEPT ![a] = "exit"]
    /\ UNCHANGED <<attempt, starts, conn, cancelled, snaps, retryArmed, backoffs,
                   active, queue, wire, delivered, typed, staleHandled, panicked>>

\* fail() as called from the handler (failAt :647-669): cancel the context,
\* drop the connection, count a backoff step.  It does not touch e.attempt.
FailVars == /\ cancelled' = cancelled \cup {attempt}
            /\ conn' = 0
            /\ retryArmed' = TRUE
            /\ backoffs' = backoffs + 1
            /\ attempt' = IF FixFailBumpsAttempt THEN attempt + 1 ELSE attempt

\* The main loop receives out[a] (the send completes) and handles it.
Deliver(a) ==
    /\ out[a] # "none"
    /\ out' = [out EXCEPT ![a] = "none"]
    /\ LET ev == out[a] IN
       /\ wst' = [wst EXCEPT ![a] = IF ev = "err" THEN "exit" ELSE "read"]
       /\ IF a # attempt
             THEN \* :178 the event belongs to another attempt.
                  /\ cancelled' = IF ev = "err" THEN cancelled \cup {a} ELSE cancelled
                  /\ UNCHANGED <<attempt, conn, retryArmed, backoffs, staleHandled,
                                 panicked>>
          ELSE
          /\ staleHandled' = (staleHandled \/ a \in cancelled)
          /\ CASE ev = "err" ->
                    \* :227-268 connection lost: reconnect with backoff; the
                    \* worker then returns and cancels its context.
                    /\ conn' = 0 /\ retryArmed' = TRUE /\ backoffs' = backoffs + 1
                    /\ cancelled' = cancelled \cup {a}
                    /\ UNCHANGED <<attempt, panicked>>
               [] ev = "conn" ->
                    \* :269-331 install the connection; retry.connected clears
                    \* retry.next (retry.go:37-42).
                    /\ conn' = a /\ retryArmed' = FALSE
                    /\ UNCHANGED <<attempt, cancelled, backoffs, panicked>>
               [] ev = "snap" ->
                    \* :382-435.  The handler may call fail() first: in
                    \* requestPending (machine_switch.go:67-69, :87, :91)
                    \* after finishSwitch (:417-421).  Then a background
                    \* endpoint answers RequestAck on e.connection (:431-435).
                    \/ /\ UNCHANGED <<attempt, conn, cancelled, retryArmed, backoffs>>
                       /\ panicked' = (panicked \/ (~active /\ conn = 0 /\ ~FixNilGuard))
                    \/ /\ conn # 0
                       /\ FailVars
                       /\ panicked' = (panicked \/ (~active /\ ~FixNilGuard))
    /\ UNCHANGED <<starts, snaps, active, queue, wire, delivered, typed>>

\* fail() from elsewhere on the main loop: a failed enqueue (:293-300),
\* a decode or graphics error (:383-390), "exit"/"restart" (:563-572),
\* the remote probe timing out (machines.go:554-556).
Fail == /\ conn # 0
        /\ FailVars
        /\ UNCHANGED <<starts, wst, out, snaps, active, queue, wire, delivered,
                       typed, staleHandled, panicked>>

\* The user types a key on the active endpoint (machine_input.go:597-611):
\* it is enqueued on the current connection or dropped when there is none.
Type == /\ active /\ typed < NInputs
        /\ typed' = typed + 1
        /\ queue' = IF conn # 0 THEN [queue EXCEPT ![conn] = Append(@, typed + 1)]
                                ELSE queue
        /\ UNCHANGED <<attempt, starts, conn, cancelled, wst, out, snaps, retryArmed,
                       backoffs, active, wire, delivered, staleHandled, panicked>>

\* The writer sends the head of its queue while its context is live
\* (machine_writer.go:39-97).
Write(a) == /\ queue[a] # <<>> /\ a \notin cancelled
            /\ wire' = [wire EXCEPT ![a] = Append(@, Head(queue[a]))]
            /\ queue' = [queue EXCEPT ![a] = Tail(@)]
            /\ UNCHANGED <<attempt, starts, conn, cancelled, wst, out, snaps, retryArmed,
                           backoffs, active, delivered, typed, staleHandled, panicked>>

\* The server reads each connection's stream in order; nothing orders two
\* streams.  Bytes written before a close still arrive.
ServerRead(a) == /\ wire[a] # <<>>
                 /\ delivered' = Append(delivered, Head(wire[a]))
                 /\ wire' = [wire EXCEPT ![a] = Tail(@)]
                 /\ UNCHANGED <<attempt, starts, conn, cancelled, wst, out, snaps,
                                retryArmed, backoffs, active, queue, typed,
                                staleHandled, panicked>>

\* The user switches machines (machine_switch.go:98-136).
Switch == /\ active' = ~active
          /\ UNCHANGED <<attempt, starts, conn, cancelled, wst, out, snaps, retryArmed,
                         backoffs, queue, wire, delivered, typed, staleHandled, panicked>>

Next == \/ Start \/ Fail \/ Type \/ Switch
        \/ \E a \in Attempts : WorkerProduce(a) \/ WorkerDrop(a) \/ Deliver(a)
                               \/ Write(a) \/ ServerRead(a)

\* The supervisor, the workers and the main loop keep running.  Fail,
\* Type and Switch are environment choices and are not forced.
Spec == /\ Init /\ [][Next]_vars
        /\ WF_vars(Start)
        /\ \A a \in Attempts : WF_vars(WorkerProduce(a)) /\ WF_vars(Deliver(a))
                               /\ WF_vars(Write(a)) /\ WF_vars(ServerRead(a))

-----------------------------------------------------------------------------
TypeOK == /\ attempt \in 0..(2 * MaxStarts)
          /\ starts \in 0..MaxStarts
          /\ conn \in 0..(2 * MaxStarts)
          /\ cancelled \subseteq Attempts
          /\ wst \in [Attempts -> {"idle", "dial", "read", "exit"}]
          /\ out \in [Attempts -> {"none", "conn", "snap", "err"}]
          /\ snaps \in [Attempts -> 0..MaxSnaps]
          /\ retryArmed \in BOOLEAN /\ backoffs \in Nat
          /\ active \in BOOLEAN /\ typed \in 0..NInputs
          /\ staleHandled \in BOOLEAN /\ panicked \in BOOLEAN

\* Events are handled only from the current, live generation (BUG-C1).
NoStaleEvent == ~staleHandled
\* One disconnect advances the backoff by one step (BUG-C1).
OneBackoffPerAttempt == backoffs <= 1
\* Nothing is enqueued on a nil connection (BUG-C2).
NoEnqueueOnNil == ~panicked
\* The installed connection belongs to the current attempt.
AttemptConsistent == conn # 0 => conn = attempt
\* Each key reaches the server at most once.
Range(s) == {s[i] : i \in DOMAIN s}
InputsAtMostOnce == Cardinality(Range(delivered)) = Len(delivered)
\* Keys reach the server in the order they were typed.
InputsInOrder == \A i, j \in DOMAIN delivered : i < j => delivered[i] < delivered[j]

\* Liveness: the endpoint ends up connected or uses up its attempts.
OnlineOrGaveUp == <>(conn # 0 \/ starts = MaxStarts)
=============================================================================
