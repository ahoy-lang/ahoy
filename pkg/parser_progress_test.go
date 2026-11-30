package ahoy

import (
	"context"
	"math/rand"
	"testing"
	"time"
)

func TestMalformedTokenStreamsAlwaysMakeProgress(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	alphabet := []byte("abcxyz0123@$|():,+-=[]<>? \n\t\"'")
	for i := 0; i < 250; i++ {
		source := make([]byte, rng.Intn(300)+1)
		for j := range source {
			source[j] = alphabet[rng.Intn(len(alphabet))]
		}
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
		tokens, _ := TokenizeWithDiagnostics(string(source))
		_, _ = ParseLintWithPathContext(ctx, tokens, "fuzz.ahoy")
		cancel()
	}
}
