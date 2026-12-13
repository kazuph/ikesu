import IkesuLayout.Model

namespace IkesuLayout

def floatOps : RatioOps Float where
  clamp r := if r.isNaN then 0.5 else max 0.1 (min 0.9 r)
  half := 0.5
  frac a b := a.toFloat / b.toFloat
  add := (· + ·)
  eq := (· == ·)
  cut n r :=
    -- Go lengths are nonnegative machine ints, which fit in UInt64.
    let rounded := (n.toUInt64.toFloat32 * r.toFloat32).toFloat.round
    if rounded.isNaN || rounded.isInf || rounded < 0 || rounded >= 9223372036854775808.0
    then 0
    else rounded.toUInt64.toNat

-- ResizeDir normalizes the request and chooses a signed delta before the
-- tree update. The abstract update only needs RatioOps.add.
def resizeDelta (dir : Nav) (amount : Float) : Float :=
  let amount := if amount <= 0 then 0.05 else amount
  match dir with
  | .left | .up => -amount
  | .right | .down => amount

end IkesuLayout
