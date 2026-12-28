package config

import (
	"fmt"
	"maps"
	"net"
	"net/url"
	"slices"
)

// LLMConfig says which language models a script can call with llm.call.
type LLMConfig struct {
	// Providers in the order they are tried.
	Providers []LLMProvider
	Agents    map[string]LLMAgent
}

// LLMProvider is an address that answers OpenAI's chat completions requests.
type LLMProvider struct {
	Name      string
	BaseURL   string // without /chat/completions
	APIKeyEnv string // the environment variable that holds the key; "" sends none
	Model     string // used when neither the call nor its agent names one
}

// LLMAgent is a named set of defaults for a call. A zero field sets nothing.
type LLMAgent struct {
	Provider    string // only this one is used, without a fallback
	Model       string
	System      string
	Tools       []string
	Temperature *float64
	MaxTokens   int
	MaxRounds   int
}

// KDLLLMConfig is the llm block in KDL.
type KDLLLMConfig struct {
	Providers []KDLLLMProvider `kdl:"provider,multiple"`
	Agents    []KDLLLMAgent    `kdl:"agent,multiple"`
}

// KDLLLMProvider is a provider in an llm block.
type KDLLLMProvider struct {
	Name      string `kdl:",arg"`
	BaseURL   string `kdl:"base_url"`
	APIKeyEnv string `kdl:"api_key_env"`
	Model     string `kdl:"model"`
}

// KDLLLMAgent is an agent in an llm block.
type KDLLLMAgent struct {
	Name        string   `kdl:",arg"`
	Provider    string   `kdl:"provider"`
	Model       string   `kdl:"model"`
	System      string   `kdl:"system"`
	Tools       []string `kdl:"tools"`
	Temperature *float64 `kdl:"temperature"`
	MaxTokens   int      `kdl:"max_tokens"`
	MaxRounds   int      `kdl:"max_rounds"`
}

func (k KDLLLMConfig) toLLMConfig() (LLMConfig, error) {
	llm := LLMConfig{Agents: map[string]LLMAgent{}}
	names := map[string]bool{}
	for _, p := range k.Providers {
		if p.Name == "" {
			return llm, fmt.Errorf("llm: a provider is missing a name")
		}
		if names[p.Name] {
			return llm, fmt.Errorf("llm: duplicate provider %q", p.Name)
		}
		names[p.Name] = true
		if err := checkLLMAddress(p); err != nil {
			return llm, fmt.Errorf("llm provider %q: %w", p.Name, err)
		}
		llm.Providers = append(llm.Providers, LLMProvider(p))
	}
	for _, a := range k.Agents {
		if a.Name == "" {
			return llm, fmt.Errorf("llm: an agent is missing a name")
		}
		if _, dup := llm.Agents[a.Name]; dup {
			return llm, fmt.Errorf("llm: duplicate agent %q", a.Name)
		}
		if a.MaxTokens < 0 || a.MaxRounds < 0 {
			return llm, fmt.Errorf("llm agent %q: max_tokens and max_rounds must not be negative", a.Name)
		}
		llm.Agents[a.Name] = LLMAgent{
			Provider:    a.Provider,
			Model:       a.Model,
			System:      a.System,
			Tools:       a.Tools,
			Temperature: a.Temperature,
			MaxTokens:   a.MaxTokens,
			MaxRounds:   a.MaxRounds,
		}
	}
	return llm, nil
}

func checkLLMAddress(p KDLLLMProvider) error {
	u, err := url.Parse(p.BaseURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf(`base_url must be an address such as "https://api.openai.com/v1"`)
	}
	if u.User != nil {
		return fmt.Errorf("base_url must not hold a user name or password; use api_key_env")
	}
	ip := net.ParseIP(u.Hostname())
	local := u.Hostname() == "localhost" || (ip != nil && ip.IsLoopback())
	if u.Scheme == "http" && p.APIKeyEnv != "" && !local {
		return fmt.Errorf("base_url must be https, as the key would be readable on the network")
	}
	return nil
}

// mergeLLM adds the entries of over to those of base. An entry of over replaces
// the one of the same name as a whole, so that a key never goes to an address
// from another file, and over's providers are tried first.
func mergeLLM(base, over LLMConfig) LLMConfig {
	merged := LLMConfig{Providers: slices.Clone(over.Providers), Agents: map[string]LLMAgent{}}
	for _, p := range base.Providers {
		if !slices.ContainsFunc(over.Providers, func(o LLMProvider) bool { return o.Name == p.Name }) {
			merged.Providers = append(merged.Providers, p)
		}
	}
	maps.Copy(merged.Agents, base.Agents)
	maps.Copy(merged.Agents, over.Agents)
	return merged
}
