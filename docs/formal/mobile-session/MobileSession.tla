---------------------------- MODULE MobileSession ----------------------------
(***************************************************************************)
(* One relay room (apps/relay/src/room.js) together with the bridge's     *)
(* mobile hub (internal/bridge/android/hub.go, relay.go) and the phones.  *)
(* It extends relay-slots/RelaySlots.tla with:                             *)
(*   - the pair role (role 2) next to the app role (role 1),              *)
(*   - bridge absence, loss and replacement by a second bridge daemon,    *)
(*   - the Noise handshake as the bridge really orders it: the session    *)
(*     whose handshake finishes last evicts the device's other sessions,  *)
(*   - the device list: devices.json, the hub's copy, the ALLOW frames    *)
(*     the bridge sends and the list the relay enforces.                  *)
(*                                                                         *)
(* Current code = every Fix* constant FALSE. Each Fix* constant switches  *)
(* one part to the intended fixed behaviour (see the action comments).    *)
(*   FixHsOrder: a finished handshake evicts only older sockets of the    *)
(*               device; if a newer one is already ready it closes itself *)
(*               (BUG-B07).                                                *)
(*   FixAllow:   the ALLOW resend on connect and SetAllow are serialized, *)
(*               so the resend always carries the latest list (BUG-B06).  *)
(*   FixReplace: a bridge whose relay socket was closed as "replaced"     *)
(*               stops reconnecting instead of evicting the other bridge  *)
(*               (BUG-B08).                                                *)
(*   FixBuffer:  the relay keeps an app's first message until a bridge   *)
(*               is there instead of discarding it (BUG-R1).               *)
(* Use* constants switch environment events on, to keep each cfg small.   *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets, Sequences

CONSTANTS Devices,       \* registered phones (app role, /v1/app)
          PairPhones,    \* phones that hold a pairing QR (pair role, /v1/pair)
          Bridges,       \* bridge daemons configured for this room
          MaxApps,       \* MAX_APPS in room.js:3
          MaxSockets,    \* bound on phone connection attempts (finite model)
          FixHsOrder, FixAllow, FixReplace, FixBuffer,
          UseRevoke,     \* `ikesu bridge android revoke` may run
          UsePairing,    \* a pairing (QR) may be started
          UseNetLoss,    \* phones may lose their network (half-open sockets)
          UseBridgeLoss, \* the bridge's relay socket may die
          InitBridgeOn   \* a bridge is connected in the initial state

ASSUME Devices \cap PairPhones = {}
ASSUME Devices \cup PairPhones # {} /\ Bridges # {}
ASSUME MaxApps \in Nat \ {0} /\ MaxSockets \in Nat \ {0}

Phones == Devices \cup PairPhones
Ids == 1..MaxSockets
None == "none"
Role(d) == IF d \in Devices THEN "app" ELSE "pair"
FirstBridge == CHOOSE b \in Bridges : TRUE
DefaultPhone == CHOOSE p \in Phones : TRUE

VARIABLES
    sockets,     \* app/pair WebSockets the relay holds (getWebSockets("app"))
    holder,      \* holder[d] = id of the socket phone d uses, 0 = none
    nextId,      \* next socket id; ids grow with connection time
    sess,        \* sess[i] = the bridge hub's session for socket i
    hsBusy,      \* socket whose handshake the bridge read loop runs, 0 = none
    busyDev,     \* device of that socket (meaningful when hsBusy # 0)
    bstate,      \* bstate[b] = "on" while bridge b holds a relay socket
    linked,      \* the relay has a current bridge (room.js:32-38 bridge())
    cur,         \* that bridge (meaningful when linked)
    retired,     \* FixReplace: bridge b was replaced and stopped
    devFile,     \* devices.json
    hubDevs,     \* the hub's loaded device list (hub.go:229)
    allowFrame,  \* RelayClient.allowFrame (relay.go:315)
    pend,        \* list snapshotted by connectOnce, not yet written (relay.go:187)
    pendOn,      \* that write is still pending (relay.go:200-207)
    wire,        \* ALLOW frames in flight from the current bridge to the relay
    relayAllow,  \* this.allow in the relay (room.js:226)
    pairing,     \* a pairing is active in the hub (hub.go:525)
    liveEvicted  \* history: a handshake evicted the live socket a phone uses

vars == <<sockets, holder, nextId, sess, hsBusy, busyDev, bstate, linked, cur,
          retired, devFile, hubDevs, allowFrame, pend, pendOn, wire, relayAllow,
          pairing, liveEvicted>>

\* hs: "sent" = the phone sent its first Noise message (RelayLink.kt:82) and the
\* relay has not handed it on yet; "done" = the bridge took it; "lost" = the
\* relay discarded it because no bridge was there (room.js:184-185).
Socket == [id : Ids, dev : Phones, role : {"app", "pair"}, dropped : BOOLEAN,
           halfOpen : BOOLEAN, hs : {"sent", "done", "lost"}]
\* "hs" = OPEN received, handshake not started (hub.go:374-387);
\* "checked" = keys verified, device not yet bound (hub.go:843-864);
\* "ready" = reply sent, s.ready (hub.go:885-896).
SessState == {None, "hs", "checked", "ready", "closed"}

TypeOK ==
    /\ sockets \subseteq Socket
    /\ holder \in [Phones -> 0..MaxSockets]
    /\ nextId \in 1..(MaxSockets + 1)
    /\ sess \in [Ids -> SessState]
    /\ hsBusy \in 0..MaxSockets
    /\ busyDev \in Phones
    /\ bstate \in [Bridges -> {"off", "on"}]
    /\ linked \in BOOLEAN
    /\ cur \in Bridges
    /\ retired \in [Bridges -> BOOLEAN]
    /\ devFile \subseteq Devices
    /\ hubDevs \subseteq Devices
    /\ allowFrame \subseteq Devices
    /\ pend \subseteq Devices
    /\ pendOn \in BOOLEAN
    /\ \A k \in 1..Len(wire) : wire[k] \subseteq Devices
    /\ relayAllow \subseteq Devices
    /\ pairing \in BOOLEAN
    /\ liveEvicted \in BOOLEAN

Init ==
    /\ sockets = {}
    /\ holder = [d \in Phones |-> 0]
    /\ nextId = 1
    /\ sess = [i \in Ids |-> None]
    /\ hsBusy = 0
    /\ busyDev = DefaultPhone
    /\ bstate = [b \in Bridges |-> IF InitBridgeOn /\ b = FirstBridge THEN "on" ELSE "off"]
    /\ linked = InitBridgeOn
    /\ cur = FirstBridge
    /\ retired = [b \in Bridges |-> FALSE]
    /\ devFile = Devices
    /\ hubDevs = Devices
    /\ allowFrame = Devices
    /\ pend = {}
    /\ pendOn = FALSE
    /\ wire = <<>>
    /\ relayAllow = Devices
    /\ pairing = FALSE
    /\ liveEvicted = FALSE

\* room.js:110-112 liveApps(): dropped sockets do not count.
Counted == Cardinality({s \in sockets : ~s.dropped})
SockIds == {s.id : s \in sockets}
\* dropApp (room.js:148-153) on every socket whose id is in C.
DropSet(C) == {IF s.id \in C THEN [s EXCEPT !.dropped = TRUE] ELSE s : s \in sockets}
\* session.close (hub.go:705-747) for every session whose id is in C.
CloseSet(C) == [i \in Ids |-> IF i \in C /\ sess[i] # None THEN "closed" ELSE sess[i]]
\* OnReset (hub.go:416-426): every session closes.
AllClosed == [i \in Ids |-> IF sess[i] # None THEN "closed" ELSE None]

(***************************************************************************)
(* Phones                                                                  *)
(***************************************************************************)

\* The phone opens a socket (RelayLink.kt:72-82 sends its first Noise message
\* as soon as it opens). index.js:79-128 maps /v1/app to role 1 and /v1/pair
\* to role 2. room.js:43 answers 403 to an app the ALLOW list lacks (not
\* modelled as a step: the phone stays without a socket). room.js:69-83: when
\* full, a role-1 socket drops the same peer's sockets (notify: the bridge
\* closes their sessions, hub.go:406-412); room.js:84-86 then 429. room.js:98-
\* 103: with a bridge, OPEN goes out at once (hub.go:356-393 makes a session).
Connect(d) ==
    LET r == Role(d)
        i == nextId
        own == {s.id : s \in {t \in sockets : t.dev = d /\ t.role = "app" /\ ~t.dropped}}
        replace == r = "app" /\ Counted >= MaxApps
        after == IF replace THEN DropSet(own) ELSE sockets
        afterCount == Cardinality({s \in after : ~s.dropped})
        closed == IF replace THEN CloseSet(own) ELSE sess
        new == [id |-> i, dev |-> d, role |-> r, dropped |-> FALSE,
                halfOpen |-> FALSE, hs |-> "sent"]
    IN /\ holder[d] = 0
       /\ nextId <= MaxSockets
       /\ r = "app" => d \in relayAllow
       /\ afterCount < MaxApps
       /\ sockets' = after \cup {new}
       /\ holder' = [holder EXCEPT ![d] = i]
       /\ nextId' = nextId + 1
       /\ sess' = IF linked THEN [closed EXCEPT ![i] = "hs"] ELSE closed
       /\ UNCHANGED <<hsBusy, busyDev, bstate, linked, cur, retired, devFile, hubDevs,
                      allowFrame, pend, pendOn, wire, relayAllow, pairing, liveEvicted>>

\* Network switch: the phone forgets the socket without a close handshake.
\* A first message it already sent may still reach the relay later.
LoseNetwork(d) ==
    /\ UseNetLoss
    /\ holder[d] # 0
    /\ sockets' = {IF s.id = holder[d] THEN [s EXCEPT !.halfOpen = TRUE] ELSE s : s \in sockets}
    /\ holder' = [holder EXCEPT ![d] = 0]
    /\ UNCHANGED <<nextId, sess, hsBusy, busyDev, bstate, linked, cur, retired, devFile,
                   hubDevs, allowFrame, pend, pendOn, wire, relayAllow, pairing, liveEvicted>>

\* The phone closes its socket (its 20/30 s timeouts, RelayLink.kt:74,81, or
\* the user). room.js:235-253 closed(): CLOSE to the bridge (hub.go:406-412).
PhoneCloses(d) ==
    /\ holder[d] # 0
    /\ sockets' = {s \in sockets : s.id # holder[d]}
    /\ sess' = CloseSet({holder[d]})
    /\ holder' = [holder EXCEPT ![d] = 0]
    /\ UNCHANGED <<nextId, hsBusy, busyDev, bstate, linked, cur, retired, devFile, hubDevs,
                   allowFrame, pend, pendOn, wire, relayAllow, pairing, liveEvicted>>

\* A live peer answers the relay's close frame; the relay forgets the socket
\* and the phone learns it has no connection. A half-open socket never does.
CloseAck(i) ==
    /\ \E s \in sockets : s.id = i /\ s.dropped /\ ~s.halfOpen
    /\ sockets' = {s \in sockets : s.id # i}
    /\ holder' = [d \in Phones |-> IF holder[d] = i THEN 0 ELSE holder[d]]
    /\ sess' = CloseSet({i})
    /\ UNCHANGED <<nextId, hsBusy, busyDev, bstate, linked, cur, retired, devFile, hubDevs,
                   allowFrame, pend, pendOn, wire, relayAllow, pairing, liveEvicted>>

(***************************************************************************)
(* Handshake                                                               *)
(***************************************************************************)

\* The relay forwards the phone's first message (room.js:176-190) and the
\* bridge read loop (relay.go:242-245, hub.go:396-403, 787-797) runs the
\* first half of the handshake (hub.go:842-864): app = the device is in the
\* hub's list and the key matches; pair = a pairing is active and matches
\* (hub.go:868-879). Failure closes the session and asks the relay to close
\* the socket (close(true,true), relay.go:348-361, room.js:209). The read
\* loop is single threaded, so only one handshake runs at a time.
HsArrive(i) ==
    /\ linked
    /\ hsBusy = 0
    /\ sess[i] = "hs"
    /\ \E s \in sockets :
         /\ s.id = i /\ s.hs = "sent" /\ ~s.dropped
         /\ LET ok == IF s.role = "app" THEN s.dev \in hubDevs ELSE pairing
            IN IF ok
               THEN /\ sess' = [sess EXCEPT ![i] = "checked"]
                    /\ hsBusy' = i
                    /\ busyDev' = s.dev
                    /\ sockets' = (sockets \ {s}) \cup {[s EXCEPT !.hs = "done"]}
               ELSE /\ sess' = [sess EXCEPT ![i] = "closed"]
                    /\ hsBusy' = 0
                    /\ busyDev' = DefaultPhone
                    /\ sockets' = (sockets \ {s}) \cup {[s EXCEPT !.hs = "done", !.dropped = TRUE]}
    /\ UNCHANGED <<holder, nextId, bstate, linked, cur, retired, devFile, hubDevs,
                   allowFrame, pend, pendOn, wire, relayAllow, pairing, liveEvicted>>

\* BUG-R1: with no bridge the relay discards the app's message
\* (room.js:184-185) while it keeps the socket waiting for 30 s (room.js:101-
\* 103). FixBuffer: the relay keeps it until a bridge arrives.
RelayDropData(i) ==
    /\ ~FixBuffer
    /\ ~linked
    /\ \E s \in sockets :
         /\ s.id = i /\ s.hs = "sent" /\ ~s.dropped
         /\ sockets' = (sockets \ {s}) \cup {[s EXCEPT !.hs = "lost"]}
    /\ UNCHANGED <<holder, nextId, sess, hsBusy, busyDev, bstate, linked, cur, retired,
                   devFile, hubDevs, allowFrame, pend, pendOn, wire, relayAllow, pairing,
                   liveEvicted>>

\* Second half (hub.go:865-911): bind the device, send the reply, mark
\* ready, then evictOtherAppSessions (hub.go:914-932) closes every other
\* non-closed app session bound to the same device, whatever its age, and
\* asks the relay to close those sockets (room.js:209, notify=false). The
\* code evicts even when this session was closed meanwhile (dev is bound).
\* FixHsOrder: if a newer socket of the device is already ready, close this
\* one instead; otherwise evict only the older ones.
HsBind(i) ==
    /\ i # 0
    /\ hsBusy = i
    /\ LET d == busyDev
           app == Role(d) = "app"
           sameReady == {t \in sockets : t.dev = d /\ t.role = "app" /\ t.id # i
                                         /\ sess[t.id] = "ready"}
           newer == {t \in sameReady : t.id > i}
           selfClose == app /\ FixHsOrder /\ newer # {}
           victims == IF ~app \/ selfClose THEN {} ELSE sameReady
           kill == {t.id : t \in victims} \cup (IF selfClose THEN {i} ELSE {})
       IN /\ sess' = [j \in Ids |->
                        IF j \in kill /\ sess[j] # None THEN "closed"
                        ELSE IF j = i /\ sess[j] = "checked" THEN "ready"
                        ELSE sess[j]]
          /\ sockets' = DropSet(kill)
          /\ liveEvicted' = (liveEvicted \/
                \E t \in victims : ~t.halfOpen /\ ~t.dropped /\ holder[t.dev] = t.id)
    /\ hsBusy' = 0
    /\ busyDev' = DefaultPhone
    /\ UNCHANGED <<holder, nextId, bstate, linked, cur, retired, devFile, hubDevs,
                   allowFrame, pend, pendOn, wire, relayAllow, pairing>>

\* The 10 s handshake timer (hub.go:384-386, DefaultHandshakeTimeout
\* hub.go:33) closes a session whose first message never came, and the
\* relay drops its socket (relay.go:348-361, room.js:209).
HsTimeout(i) ==
    /\ linked
    /\ sess[i] = "hs"
    /\ hsBusy # i
    /\ sess' = [sess EXCEPT ![i] = "closed"]
    /\ sockets' = DropSet({i})
    /\ UNCHANGED <<holder, nextId, hsBusy, busyDev, bstate, linked, cur, retired, devFile,
                   hubDevs, allowFrame, pend, pendOn, wire, relayAllow, pairing, liveEvicted>>

\* With no bridge, the relay's alarm drops apps that waited 30 s
\* (room.js:128-145, 1013).
AlarmDrop(i) ==
    /\ ~linked
    /\ \E s \in sockets : s.id = i /\ ~s.dropped
    /\ sockets' = DropSet({i})
    /\ UNCHANGED <<holder, nextId, sess, hsBusy, busyDev, bstate, linked, cur, retired,
                   devFile, hubDevs, allowFrame, pend, pendOn, wire, relayAllow, pairing,
                   liveEvicted>>

(***************************************************************************)
(* Bridges                                                                 *)
(***************************************************************************)

\* connectOnce (relay.go:161-207, retried by runLoop relay.go:132-159, which
\* resets the delay to 1 s on every successful connect, relay.go:188).
\* room.js:49-66: a new bridge marks the old one replaced, closes it, and
\* drops every app socket (1012); the old bridge's read fails and OnReset
\* closes its sessions (relay.go:139-141, hub.go:416-426). With no old
\* bridge, waiting apps get OPEN (room.js:63-64). The new connection resends
\* the ALLOW list snapshotted under c.mu (relay.go:185-189) but writes it
\* later without the lock (relay.go:200-207): FixAllow writes it atomically.
BridgeConnect(b) ==
    /\ bstate[b] = "off"
    /\ FixReplace => ~retired[b]
    /\ IF linked
       THEN /\ sockets' = DropSet(SockIds)
            /\ sess' = AllClosed
            /\ bstate' = [bstate EXCEPT ![b] = "on", ![cur] = "off"]
            /\ retired' = IF FixReplace THEN [retired EXCEPT ![cur] = TRUE] ELSE retired
       ELSE /\ sockets' = sockets
            /\ sess' = [j \in Ids |-> IF \E s \in sockets : s.id = j /\ ~s.dropped
                                      THEN "hs" ELSE sess[j]]
            /\ bstate' = [bstate EXCEPT ![b] = "on"]
            /\ retired' = retired
    /\ linked' = TRUE
    /\ cur' = b
    /\ hsBusy' = 0
    /\ busyDev' = DefaultPhone
    /\ IF FixAllow
       THEN /\ wire' = <<allowFrame>>
            /\ pendOn' = FALSE
            /\ pend' = {}
       ELSE /\ wire' = <<>>
            /\ pendOn' = TRUE
            /\ pend' = allowFrame
    /\ UNCHANGED <<holder, nextId, devFile, hubDevs, allowFrame, relayAllow, pairing,
                   liveEvicted>>

\* The delayed resend of connectOnce (relay.go:200-207).
ConnWriteAllow ==
    /\ pendOn
    /\ linked
    /\ wire' = Append(wire, pend)
    /\ pendOn' = FALSE
    /\ pend' = {}
    /\ UNCHANGED <<sockets, holder, nextId, sess, hsBusy, busyDev, bstate, linked, cur,
                   retired, devFile, hubDevs, allowFrame, relayAllow, pairing, liveEvicted>>

\* The bridge's relay socket dies (ping loss relay.go:254-282, network).
\* room.js:244-249: the relay drops every app (1001). OnReset closes every
\* session. Frames still in flight from it are ignored (room.js:194).
BridgeLost(b) ==
    /\ UseBridgeLoss
    /\ linked
    /\ cur = b
    /\ bstate' = [bstate EXCEPT ![b] = "off"]
    /\ linked' = FALSE
    /\ cur' = FirstBridge
    /\ sockets' = DropSet(SockIds)
    /\ sess' = AllClosed
    /\ hsBusy' = 0
    /\ busyDev' = DefaultPhone
    /\ wire' = <<>>
    /\ pendOn' = FALSE
    /\ pend' = {}
    /\ UNCHANGED <<holder, nextId, retired, devFile, hubDevs, allowFrame, relayAllow,
                   pairing, liveEvicted>>

(***************************************************************************)
(* Device list and ALLOW                                                   *)
(***************************************************************************)

\* `ikesu bridge android revoke` removes the device from devices.json.
Revoke(d) ==
    /\ UseRevoke
    /\ d \in devFile
    /\ devFile' = devFile \ {d}
    /\ UNCHANGED <<sockets, holder, nextId, sess, hsBusy, busyDev, bstate, linked, cur,
                   retired, hubDevs, allowFrame, pend, pendOn, wire, relayAllow, pairing,
                   liveEvicted>>

\* ReloadDevices (hub.go:216-283, polled by runtime.go:164): load the list,
\* SetAllow (relay.go:297-323: store allowFrame, write it if c.ws # nil),
\* then close app sessions whose device is gone. Sessions whose device is
\* not bound yet ("hs", "checked") are skipped (hub.go:261).
Reload ==
    /\ hubDevs # devFile
    /\ LET gone == {s.id : s \in {t \in sockets : t.role = "app" /\ sess[t.id] = "ready"
                                                  /\ t.dev \notin devFile}}
       IN /\ sess' = CloseSet(gone)
          /\ sockets' = DropSet(gone)
    /\ hubDevs' = devFile
    /\ allowFrame' = devFile
    /\ wire' = IF linked THEN Append(wire, devFile) ELSE wire
    /\ UNCHANGED <<holder, nextId, hsBusy, busyDev, bstate, linked, cur, retired, devFile,
                   pend, pendOn, relayAllow, pairing, liveEvicted>>

\* The relay applies an ALLOW frame (room.js:200, 213-233): an unchanged list
\* is ignored (room.js:220); otherwise it is stored and every app socket of
\* a device not in it is dropped with CLOSE to the bridge (1008).
RelayAllow ==
    /\ wire # <<>>
    /\ LET L == Head(wire)
           revoked == {s.id : s \in {t \in sockets : t.role = "app" /\ ~t.dropped
                                                     /\ t.dev \notin L}}
       IN IF L = relayAllow
          THEN UNCHANGED <<relayAllow, sockets, sess>>
          ELSE /\ relayAllow' = L
               /\ sockets' = DropSet(revoked)
               /\ sess' = CloseSet(revoked)
    /\ wire' = Tail(wire)
    /\ UNCHANGED <<holder, nextId, hsBusy, busyDev, bstate, linked, cur, retired, devFile,
                   hubDevs, allowFrame, pend, pendOn, pairing, liveEvicted>>

(***************************************************************************)
(* Pairing                                                                 *)
(***************************************************************************)

\* StartPairing (hub.go:506-540).
PairStart ==
    /\ UsePairing
    /\ ~pairing
    /\ pairing' = TRUE
    /\ UNCHANGED <<sockets, holder, nextId, sess, hsBusy, busyDev, bstate, linked, cur,
                   retired, devFile, hubDevs, allowFrame, pend, pendOn, wire, relayAllow,
                   liveEvicted>>

\* The pairing ends (5 min TTL hub.go:530-538, confirm hub.go:642, Stop):
\* ClosePairing closes every pair session and asks the relay to close
\* their sockets (hub.go:662-688).
PairEnd ==
    /\ pairing
    /\ LET ps == {s.id : s \in {t \in sockets : t.role = "pair"
                                                /\ sess[t.id] \in {"hs", "checked", "ready"}}}
       IN /\ sess' = CloseSet(ps)
          /\ sockets' = DropSet(ps)
    /\ pairing' = FALSE
    /\ UNCHANGED <<holder, nextId, hsBusy, busyDev, bstate, linked, cur, retired, devFile,
                   hubDevs, allowFrame, pend, pendOn, wire, relayAllow, liveEvicted>>

(***************************************************************************)
(* Specification                                                           *)
(***************************************************************************)

\* Steps the relay and the bridge take on their own (timers, read loops,
\* reconnects). Phones, revocation, starting a pairing and losing the
\* bridge's socket are the environment.
Internal ==
    \/ \E i \in Ids : HsArrive(i) \/ HsBind(i) \/ HsTimeout(i) \/ CloseAck(i)
                      \/ AlarmDrop(i) \/ RelayDropData(i)
    \/ \E b \in Bridges : BridgeConnect(b)
    \/ ConnWriteAllow
    \/ RelayAllow
    \/ Reload
    \/ PairEnd

Next ==
    \/ \E d \in Phones : Connect(d) \/ LoseNetwork(d) \/ PhoneCloses(d)
    \/ \E d \in Devices : Revoke(d)
    \/ PairStart
    \/ \E b \in Bridges : BridgeLost(b)
    \/ Internal

Spec == Init /\ [][Next]_vars

\* Timers fire, read loops run and bridges reconnect.
Fairness ==
    /\ \A i \in Ids : /\ WF_vars(HsArrive(i))
                      /\ WF_vars(HsBind(i))
                      /\ WF_vars(HsTimeout(i))
                      /\ WF_vars(CloseAck(i))
                      /\ WF_vars(AlarmDrop(i))
    /\ \A b \in Bridges : WF_vars(BridgeConnect(b))
    /\ WF_vars(ConnWriteAllow)
    /\ WF_vars(RelayAllow)
    /\ WF_vars(Reload)
    /\ WF_vars(PairEnd)

LiveSpec == Spec /\ Fairness

(***************************************************************************)
(* Properties                                                              *)
(***************************************************************************)

Ready(d) == /\ holder[d] # 0
            /\ sess[holder[d]] = "ready"
            /\ \E s \in sockets : s.id = holder[d] /\ ~s.dropped

\* The relay never counts more than MaxApps sockets.
SlotBound == Counted <= MaxApps

\* Sanity: a dropped socket never has a ready session; one bridge at most.
Consistent ==
    /\ \A s \in sockets : s.dropped => sess[s.id] # "ready"
    /\ \A b \in Bridges : bstate[b] = "on" <=> (linked /\ cur = b)

\* No stable lockout (RelaySlots), now for both roles: a phone that may
\* connect is refused (429) while no internal step can ever free a slot.
\* Only meaningful when the phones are not more than MaxApps.
Eligible(d) == Role(d) = "pair" \/ (d \in relayAllow /\ d \in devFile)
CanReplace(d) == Role(d) = "app" /\ \E s \in sockets : s.dev = d /\ s.role = "app" /\ ~s.dropped
Refused(d) == holder[d] = 0 /\ Eligible(d) /\ Counted >= MaxApps /\ ~CanReplace(d)
Stuck == ~ENABLED Internal
NoStableLockout == ~(\E d \in Phones : Refused(d) /\ Stuck)

\* BUG-B07: a handshake never evicts the ready socket a phone is using.
NoLiveEvicted == ~liveEvicted

\* Nothing about the device list is in flight.
Settled == wire = <<>> /\ ~pendOn /\ hubDevs = devFile /\ hsBusy = 0

\* BUG-B06: once settled with a bridge, the relay enforces devices.json.
AllowFresh == (Settled /\ linked) => relayAllow = devFile

\* Once settled, no revoked device has a ready session.
RevokedNotReady ==
    Settled => \A s \in sockets :
                 (s.role = "app" /\ sess[s.id] = "ready" /\ ~s.dropped) => s.dev \in devFile

\* BUG-R1: the relay never keeps (and counts) a socket whose first message
\* it has thrown away.
NoLostHandshake == \A s \in sockets : ~s.dropped => s.hs # "lost"

\* Liveness: every socket a phone holds eventually becomes ready or goes
\* away (each wait has a timeout).
HeldSocketResolves == \A d \in Phones : (holder[d] # 0) ~> (Ready(d) \/ holder[d] = 0)

\* Liveness (BUG-B08): the bridges eventually stop replacing each other.
BridgeSettles == <>[](\A b \in Bridges : bstate[b] = "on" \/ retired[b])
=============================================================================
