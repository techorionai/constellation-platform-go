package celexpr_test

import (
	"context"
	"fmt"

	"github.com/techorionai/constellation-platform-go/celexpr"
)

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
