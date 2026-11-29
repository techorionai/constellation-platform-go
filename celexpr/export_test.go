package celexpr

import "time"

// EvalTimeout returns the time limit of the program for tests.
func (p *Program) EvalTimeout() time.Duration { return p.timeout }
