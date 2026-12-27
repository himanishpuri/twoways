package engine

import (
	"fmt"
	"testing"

	"github.com/himanishpuri/twoways/internal/lang"
	"github.com/himanishpuri/twoways/internal/world"
)

const loop = `package flow

func workflow(n int) {
	for i := 0; i < n; i++ {
		step("work.do", i)
	}
}
`

// BenchmarkRecover measures opening a store holding n events and reaching
// the next live call.
func BenchmarkRecover(b *testing.B) {
	p := compile(b, loop)
	for _, mode := range [][2]string{{"replay", "replay-args"}, {"snapshot", "snapshot-pin"}} {
		st, _ := Find(mode[1])
		for _, n := range []int{10, 100, 1000, 10000} {
			b.Run(fmt.Sprintf("%s/%d", mode[0], n), func(b *testing.B) {
				dir := b.TempDir()
				in := int64(n + 1)
				store, state, err := Open(dir, st, in)
				if err != nil {
					b.Fatal(err)
				}
				_, err = Run(p, in, state, st, "run", &stopAfter{world.NewFake(nil, nil), n}, n+10, store.Hooks())
				store.Close()
				if err != errStop {
					b.Fatal(err)
				}
				b.ResetTimer()
				for b.Loop() {
					store, state, err := Open(dir, st, in)
					if err != nil {
						b.Fatal(err)
					}
					if _, err := Run(p, in, state, st, "run", &stopAfter{n: 0}, n+10, Hooks{}); err != errStop {
						b.Fatal(err)
					}
					store.Close()
				}
			})
		}
	}
}

// BenchmarkCommit measures one durable step: the world call plus the saves
// the strategy makes around it.
func BenchmarkCommit(b *testing.B) {
	p := compile(b, loop)
	for _, name := range []string{"replay-args", "replay-intent", "snapshot-pin"} {
		st, _ := Find(name)
		b.Run(name, func(b *testing.B) {
			store, state, err := Open(b.TempDir(), st, int64(b.N))
			if err != nil {
				b.Fatal(err)
			}
			defer store.Close()
			b.ResetTimer()
			if _, err := Run(p, lang.Value(int64(b.N)), state, st, "run", world.NewFake(nil, nil), b.N+10, store.Hooks()); err != nil {
				b.Fatal(err)
			}
		})
	}
}
