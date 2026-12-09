package guard

import "testing"

// This input needs a second pass: masking the bearer token joins what is left
// into a URL credential match.
const twoPassSecret = "0000 000'AuthoriZation:Bearer A://0:\"@00000000000000"

func TestRedactSecretsIsIdempotentOnAMultiPassInput(t *testing.T) {
	t.Parallel()
	once := RedactSecrets(twoPassSecret)
	if twice := RedactSecrets(once); twice != once {
		t.Fatalf("not idempotent:\nonce:  %q\ntwice: %q", once, twice)
	}
	if once == twoPassSecret {
		t.Fatalf("nothing was masked: %q", once)
	}
}

// When the pass limit runs out before the text stops changing, the whole text
// becomes a fixed mask, which is itself stable.
func TestRedactUntilStableMasksWholeTextWhenPassesRunOut(t *testing.T) {
	t.Parallel()
	if first := maskSpans(twoPassSecret, secretSpans(twoPassSecret)); maskSpans(first, secretSpans(first)) == first {
		t.Fatalf("test input no longer needs a second pass: %q", first)
	}
	got := redactUntilStable(twoPassSecret, 1)
	if got != unstableRedaction {
		t.Fatalf("redactUntilStable(_, 1) = %q, want %q", got, unstableRedaction)
	}
	if again := RedactSecrets(got); again != got {
		t.Fatalf("fixed mask is not stable: %q", again)
	}
}
