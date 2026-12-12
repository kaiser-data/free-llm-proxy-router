package main

import (
	"fmt"
	"github.com/expr-lang/expr"
)

type Env struct {
	// Request context (select, record): fields from the incoming request.
	PromptTokens int    `expr:"select,record"`
	MaxTokens    int    `expr:"select,record"`
	Stream       bool   `expr:"select,record"`
	HasTools     bool   `expr:"select,record"`
	Model        string `expr:"select,record"`

	// Candidate context (select): fields from a catalog entry / model.
	Provider     string   `expr:"select"`
	ModelID      string   `expr:"select"`
	Free         bool     `expr:"select"`
	Tier         string   `expr:"select"`
	Context      int      `expr:"select"`
	ParamsB      float64  `expr:"select"`
	SizeClass    string   `expr:"select"`
	Caps         []string `expr:"select"`
	Family       string   `expr:"select"`
	SuccessRate  float64  `expr:"select"`
	RateHeadroom float64  `expr:"select"`
	ToolsSupported bool   `expr:"select"`
	Meta         map[string]any `expr:"select"`

	// Record context (metrics): fields from a finished request outcome.
	// Note: Provider and ModelID are shared with candidate context.
	Agent        string `expr:"record"`
	Status       int    `expr:"record"`
	ErrorKind    string `expr:"record"`
	LatencyMs    int    `expr:"record"`
	TTFTMs       int    `expr:"record"`
	CompletionTokens int `expr:"record"`
	Attempts     int    `expr:"record"`
	FallbackStep int    `expr:"record"`

	// Provider state context (scrape): fields from one provider at scrape time.
	CooldownActive bool `expr:"scrape"`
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
