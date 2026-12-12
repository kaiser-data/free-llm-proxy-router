package main

import (
	"fmt"
	"github.com/expr-lang/expr"
)

type Env struct {
	Tier string
	Provider string
	SuccessRate float64
	Agent string
}

func main() {
	program, err := expr.Compile(`Tier == "credit" ? 100 : 0`, expr.Env(Env{}))
	if err != nil {
		fmt.Printf("Error: %v\n", err)
		return
	}
	
	env := Env{Tier: "credit"}
	result, err := expr.Run(program, env)
	if err != nil {
		fmt.Printf("Run error: %v\n", err)
		return
	}
	fmt.Printf("Result: %v\n", result)
}
