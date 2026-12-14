import IkesuLayout.Float

open IkesuLayout

abbrev Decode := StateT (List Int) (Except String)

def number : Decode Int := do
  match ← get with
  | [] => throw "missing integer"
  | n :: rest =>
    set rest
    pure n

def nat : Decode Nat := do
  let n ← number
  if n < 0 then throw "negative natural number" else pure n.toNat

def flag : Decode Bool := do
  match ← nat with
  | 0 => pure false
  | 1 => pure true
  | _ => throw "invalid flag"

def ratio : Decode Float := do
  let bits ← nat
  if bits >= 2^64 then throw "invalid Float bits"
  pure (Float.ofBits bits.toUInt64)

def direction : Decode Dir := do
  pure (if ← flag then .horizontal else .vertical)

def nav : Decode Nav := do
  match ← nat with
  | 0 => pure .left
  | 1 => pure .right
  | 2 => pure .up
  | 3 => pure .down
  | _ => throw "invalid navigation direction"

def many (f : Decode α) : Nat → Decode (List α)
  | 0 => pure []
  | n + 1 => do
    let item ← f
    pure (item :: (← many f n))

def tree : Nat → Decode (Tree Float)
  | 0 => throw "tree exceeds input length"
  | n + 1 => do
    if ← flag then
      let d ← direction
      let r ← ratio
      let a ← tree n
      let b ← tree n
      pure (.split d r a b)
    else pure (.leaf (← nat))

def initial : Decode (Layout Float) := do
  if ← flag then
    let focus ← nat
    let order ← many nat (← nat)
    let root ← tree (← get).length
    pure (restore root focus order)
  else pure (new (← nat))

def operation (area : Rect) : Decode (Op Float) := do
  match ← nat with
  | 0 => pure (.splitAt (← nat) (← direction) (← nat) (← ratio) (← flag))
  | 1 => pure (.close (← nat))
  | 2 => pure (.focus (← nat))
  | 3 => pure (.cycle (← flag))
  | 4 => pure (.focusDir (← nav) area)
  | 5 => pure (.swapLeaves (← nat) (← nat))
  | 6 => pure (.rotate (← flag))
  | 7 => pure .equalize
  | 8 => pure (.moveToSide (← nat) (← nav))
  | 9 =>
    let pane ← nat
    let dir ← nav
    pure (.resizeDir pane dir (resizeDelta dir (← ratio)))
  | 10 => pure .cyclePresets
  | 11 => pure (.splitImplicit (← direction) (← nat) (← ratio) (← flag))
  | 12 => pure (.removeLeaf (← nat))
  | 13 => pure (.splitFocused (← direction) (← nat))
  | 14 => pure (.setRatioAt (← many flag (← nat)) (← ratio))
  | 15 => pure (.setOrder (← many nat (← nat)))
  | _ => throw "invalid operation"

def decodeCase : Decode (Rect × Layout Float × List (Op Float)) := do
  let area := ⟨← number, ← number, ← nat, ← nat⟩
  let state ← initial
  let ops ← many (operation area) (← nat)
  pure (area, state, ops)

def bit (b : Bool) : Int := if b then 1 else 0

def rectTokens (r : Rect) : List Int := [r.x, r.y, r.w, r.h]

def treeTokens : Tree Float → List Int
  | .leaf id => [0, id]
  | .split dir r a b => [1, bit (dir == .horizontal), (if r.isNaN then 0x7ff8000000000000 else r.toBits.toNat)] ++ treeTokens a ++ treeTokens b

def paneTokens (focus : Nat) (p : Pane) : List Int :=
  [Int.ofNat p.id] ++ rectTokens p.rect ++ [bit (p.id == focus)]

def line (tokens : List Int) : String :=
  String.intercalate " " (tokens.map toString)

def stateLine (area : Rect) (l : Layout Float) (success : Bool) : String :=
  let ps := panes floatOps l.root area
  line ([bit success, bit (wfBool l), bit (tileBool ps area), l.focus,
    l.order.length] ++ l.order.map Int.ofNat ++ treeTokens l.root ++ [Int.ofNat ps.length] ++
    ps.flatMap (paneTokens l.focus))

def handle (input : String) : Except String (List String) := do
  let tokens ← input.splitOn " " |>.mapM fun token =>
    match token.toInt? with
    | some n => pure n
    | none => throw "invalid integer"
  let ((area, state, ops), remaining) ← decodeCase.run tokens
  if !remaining.isEmpty then throw "extra integers"
  let (_, lines) := ops.foldl (fun (l, lines) op =>
    let (next, ok) := stepResult floatOps op l
    (next, stateLine area next ok :: lines)) (state, [stateLine area state true])
  pure lines.reverse

def main : IO Unit := do
  let stdin ← IO.getStdin
  let stdout ← IO.getStdout
  let constants : List Float := [0.1, 0.9, 0.5, 0.05]
  stdout.putStrLn (line (constants.map fun r => Int.ofNat r.toBits.toNat))
  stdout.flush
  repeat
    let input ← stdin.getLine
    if input.isEmpty then break
    match handle input.trimAscii.toString with
    | .error error => throw (IO.userError error)
    | .ok lines =>
      for output in lines do
        stdout.putStrLn output
      stdout.flush
