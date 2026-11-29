// Package celexpr compiles and evaluates CEL filter expressions with limits
// on the size, the nesting, and the run-time cost. The environment has the
// standard CEL macros and functions only.
package celexpr

import (
	"context"
	"errors"
	"fmt"
	"time"

	"cel.dev/cel-go/cel"
)

// Default values of Limits.
const (
	DefaultMaxExpressionBytes = 4096
	DefaultMaxRecursion       = 32
	DefaultCostLimit          = 10000
	// DefaultEvalTimeout is the default time limit of one Eval.
	DefaultEvalTimeout = 100 * time.Millisecond
	maxMessageChars    = 512
	interruptFrequency = 100
)

// Limits are the limits of Compile and Eval. A zero field gives the default.
type Limits struct {
	// MaxExpressionBytes is the largest size of an expression in bytes.
	MaxExpressionBytes int
	// MaxRecursion is the parser recursion limit.
	MaxRecursion int
	// CostLimit is the run-time cost limit of one Eval.
	CostLimit uint64
	// EvalTimeout is the time limit of one Eval. A value of 0 or less gives
	// DefaultEvalTimeout (100 ms). The limit is the shorter of this value and
	// the deadline of the context of the caller.
	EvalTimeout time.Duration
}

// Var is a variable of the environment.
type Var struct {
	Name string
	Type *cel.Type
}

// MapVar returns a variable of type map(string, dyn), for example the event.
func MapVar(name string) Var {
	return Var{Name: name, Type: cel.MapType(cel.StringType, cel.DynType)}
}

// StringVar returns a variable of type string.
func StringVar(name string) Var { return Var{Name: name, Type: cel.StringType} }

// Env is a CEL environment.
type Env struct {
	env *cel.Env
}

// NewEnv makes an environment with the variables. It has no extension library.
func NewEnv(vars ...Var) (*Env, error) {
	opts := make([]cel.EnvOption, 0, len(vars))
	for _, v := range vars {
		opts = append(opts, cel.Variable(v.Name, v.Type))
	}
	e, err := cel.NewEnv(opts...)
	if err != nil {
		return nil, fmt.Errorf("celexpr: new environment: %w", err)
	}
	return &Env{env: e}, nil
}

// CompileError is an expression that does not compile. The message has at most
// 512 characters.
type CompileError struct {
	Message string
}

func (e *CompileError) Error() string { return "celexpr: " + e.Message }

func compileErr(format string, args ...any) *CompileError {
	m := []rune(fmt.Sprintf(format, args...))
	if len(m) > maxMessageChars {
		m = m[:maxMessageChars]
	}
	return &CompileError{Message: string(m)}
}

// Program is a compiled expression. It is safe for concurrent use.
type Program struct {
	prg     cel.Program
	timeout time.Duration
}

// Compile parses and type-checks an expression. The result type must be bool
// or dyn.
func Compile(env *Env, expr string, l Limits) (*Program, error) {
	if env == nil || env.env == nil {
		return nil, errors.New("celexpr: nil environment")
	}
	if l.MaxExpressionBytes <= 0 {
		l.MaxExpressionBytes = DefaultMaxExpressionBytes
	}
	if l.MaxRecursion <= 0 {
		l.MaxRecursion = DefaultMaxRecursion
	}
	if l.CostLimit == 0 {
		l.CostLimit = DefaultCostLimit
	}
	if l.EvalTimeout <= 0 {
		l.EvalTimeout = DefaultEvalTimeout
	}
	if len(expr) > l.MaxExpressionBytes {
		return nil, compileErr("expression is larger than %d bytes", l.MaxExpressionBytes)
	}
	limited, err := env.env.Extend(cel.ParserRecursionLimit(l.MaxRecursion))
	if err != nil {
		return nil, fmt.Errorf("celexpr: limits: %w", err)
	}
	ast, iss := limited.Compile(expr)
	if iss != nil && iss.Err() != nil {
		return nil, compileErr("%s", iss.Err().Error())
	}
	if t := ast.OutputType(); !t.IsExactType(cel.BoolType) && !t.IsExactType(cel.DynType) {
		return nil, compileErr("result type is %s, not bool", t.String())
	}
	prg, err := limited.Program(ast, cel.CostLimit(l.CostLimit), cel.InterruptCheckFrequency(interruptFrequency))
	if err != nil {
		return nil, compileErr("%s", err.Error())
	}
	return &Program{prg: prg, timeout: l.EvalTimeout}, nil
}

// Eval runs the program with the variables. It returns an error if the cost
// limit is reached, the time limit of Limits.EvalTimeout ends, ctx ends, the
// expression reads a key that does not exist, or the result is not bool.
func (p *Program) Eval(ctx context.Context, vars map[string]any) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	val, _, err := p.prg.ContextEval(ctx, vars)
	if err != nil {
		return false, fmt.Errorf("celexpr: eval: %w", err)
	}
	b, ok := val.Value().(bool)
	if !ok {
		return false, errors.New("celexpr: eval: result is not bool")
	}
	return b, nil
}
