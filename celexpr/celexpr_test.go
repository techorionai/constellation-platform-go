package celexpr_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/techorionai/constellation-platform-go/celexpr"
)

func env(t *testing.T) *celexpr.Env {
	t.Helper()
	e, err := celexpr.NewEnv(celexpr.MapVar("event"))
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func event(data map[string]any) map[string]any {
	return map[string]any{"event": map[string]any{"type": "a.b.c", "data": data}}
}

// U18
func TestU18Compile(t *testing.T) {
	e := env(t)
	for _, expr := range []string{`event.type == "a.b.c" && event.data.x > 1`, `event.data.enabled`} {
		if _, err := celexpr.Compile(e, expr, celexpr.Limits{}); err != nil {
			t.Errorf("%s: %v", expr, err)
		}
	}
	p, _ := celexpr.Compile(e, `event.type == "a.b.c" && event.data.x > 1`, celexpr.Limits{})
	got, err := p.Eval(context.Background(), event(map[string]any{"x": int64(2)}))
	if err != nil || !got {
		t.Fatalf("got %v %v", got, err)
	}
}

// U19
func TestU19CompileLimits(t *testing.T) {
	e := env(t)
	cases := map[string]string{
		"4097 bytes":  "event.data.a == '" + strings.Repeat("a", 4097-len("event.data.a == ''")) + "'",
		"multi-byte":  "event.data.a == '" + strings.Repeat("é", 2049) + "'",
		"parse error": "event.data.a ==",
		"recursion":   strings.Repeat("(", 40) + "true" + strings.Repeat(")", 40),
		"not bool":    "1 + 1",
	}
	for name, expr := range cases {
		_, err := celexpr.Compile(e, expr, celexpr.Limits{})
		var ce *celexpr.CompileError
		if !errors.As(err, &ce) {
			t.Errorf("%s: got %v", name, err)
			continue
		}
		if len([]rune(ce.Message)) > 512 {
			t.Errorf("%s: message too long", name)
		}
		if name == "not bool" && !strings.Contains(ce.Message, "not bool") {
			t.Errorf("message %q", ce.Message)
		}
	}
}

// U20
func TestU20Unknown(t *testing.T) {
	e := env(t)
	for _, expr := range []string{`nope == 1`, `nofunc(event.type)`} {
		var ce *celexpr.CompileError
		if _, err := celexpr.Compile(e, expr, celexpr.Limits{}); !errors.As(err, &ce) {
			t.Errorf("%s: %v", expr, err)
		}
	}
}

// U21
func TestU21CostLimit(t *testing.T) {
	e, _ := celexpr.NewEnv(celexpr.MapVar("event"))
	p, err := celexpr.Compile(e, `event.items.all(i, event.items.all(j, i >= 0 && j >= 0))`, celexpr.Limits{CostLimit: 10000})
	if err != nil {
		t.Fatal(err)
	}
	items := make([]any, 10000)
	for i := range items {
		items[i] = int64(i)
	}
	_, err = p.Eval(context.Background(), map[string]any{"event": map[string]any{"items": items}})
	if err == nil || !strings.Contains(err.Error(), "cost") {
		t.Fatalf("got %v", err)
	}
}

// U22
func TestU22Canceled(t *testing.T) {
	p, err := celexpr.Compile(env(t), `event.type == "a"`, celexpr.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// A cheap expression can finish before the interrupt check, so use a big loop.
	big, err := celexpr.Compile(env(t), `event.items.all(i, event.items.all(j, i >= 0))`, celexpr.Limits{CostLimit: 1 << 40})
	if err != nil {
		t.Fatal(err)
	}
	items := make([]any, 3000)
	for i := range items {
		items[i] = int64(i)
	}
	if _, err := big.Eval(ctx, map[string]any{"event": map[string]any{"items": items}}); err == nil {
		t.Fatal("want error")
	}
	_ = p
}

// U23
func TestU23Has(t *testing.T) {
	p, err := celexpr.Compile(env(t), `has(event.data.x)`, celexpr.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	with, err := p.Eval(context.Background(), event(map[string]any{"x": int64(1)}))
	if err != nil || !with {
		t.Fatalf("with: %v %v", with, err)
	}
	without, err := p.Eval(context.Background(), event(map[string]any{}))
	if err != nil || without {
		t.Fatalf("without: %v %v", without, err)
	}
}

// U25
func TestU25EvalErrors(t *testing.T) {
	e := env(t)
	p, err := celexpr.Compile(e, `event.data.name`, celexpr.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Eval(context.Background(), event(map[string]any{"name": "x"})); err == nil {
		t.Error("string result: want error")
	}
	q, err := celexpr.Compile(e, `event.data.x > 1`, celexpr.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.Eval(context.Background(), event(map[string]any{})); err == nil {
		t.Error("missing key: want error")
	}
}

func Example() {
	env, _ := celexpr.NewEnv(celexpr.MapVar("event"))
	prg, err := celexpr.Compile(env, `event.type.startsWith("user.") && event.data.age >= 18`, celexpr.Limits{})
	if err != nil {
		fmt.Println(err)
		return
	}
	ok, _ := prg.Eval(context.Background(), map[string]any{
		"event": map[string]any{"type": "user.created", "data": map[string]any{"age": int64(30)}},
	})
	fmt.Println(ok)
	// Output: true
}
