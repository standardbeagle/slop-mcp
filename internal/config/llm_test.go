package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const llmBlock = `llm {
    provider "openai" {
        base_url "https://api.openai.com/v1"
        api_key_env "OPENAI_API_KEY"
        model "small"
    }
    provider "local" {
        base_url "http://localhost:11434/v1"
    }
    agent "triage" {
        provider "local"
        model "tiny"
        system "Be brief."
        tools "github.search_issues" "files.*"
        temperature 1
        max_tokens 200
        max_rounds 3
    }
    agent "plain"
}
`

func TestParseKDLConfig_LLM(t *testing.T) {
	cfg, err := ParseKDLConfig(llmBlock, SourceUser)
	require.NoError(t, err)
	one := 1.0
	assert.Equal(t, LLMConfig{
		Providers: []LLMProvider{
			{Name: "openai", BaseURL: "https://api.openai.com/v1", APIKeyEnv: "OPENAI_API_KEY", Model: "small"},
			{Name: "local", BaseURL: "http://localhost:11434/v1"},
		},
		Agents: map[string]LLMAgent{
			"triage": {Provider: "local", Model: "tiny", System: "Be brief.", Tools: []string{"github.search_issues", "files.*"},
				Temperature: &one, MaxTokens: 200, MaxRounds: 3},
			"plain": {},
		},
	}, cfg.LLM)
}

func TestParseKDLConfig_LLMErrors(t *testing.T) {
	provider := func(body string) string { return "llm {\n provider \"p\" {\n" + body + "\n }\n}\n" }
	for name, tt := range map[string]struct {
		config string
		want   []string
	}{
		"a key in the file":     {provider(`base_url "https://a.example/v1"` + "\n" + `api_key "sk-secret"`), []string{`provider "p"`, "api_key_env"}},
		"no address":            {provider(`model "m"`), []string{`provider "p"`, "base_url"}},
		"not an address":        {provider(`base_url "api.openai.com"`), []string{"base_url"}},
		"a password in it":      {provider(`base_url "https://u:sk-secret@a.example/v1"`), []string{"api_key_env"}},
		"a key without TLS":     {provider(`base_url "http://192.0.2.1/v1"` + "\n" + `api_key_env "K"`), []string{"https"}},
		"no name":               {"llm {\n provider {\n base_url \"https://a.example\"\n }\n}\n", []string{"missing a name"}},
		"unknown property":      {provider(`modle "m"`), []string{`provider "p"`, `"modle"`, "model"}},
		"unknown entry":         {"llm {\n chain \"a\"\n}\n", []string{`"chain"`, "provider, agent"}},
		"negative":              {"llm {\n agent \"a\" {\n max_tokens -1\n }\n}\n", []string{`agent "a"`, "negative"}},
		"provider twice":        {"llm {\n provider \"p\" {\n base_url \"https://a.example\"\n }\n provider \"p\" {\n base_url \"https://b.example\"\n }\n}\n", []string{"duplicate", `"p"`}},
		"mistake in an mcp too": {llmBlock + "mcp \"a\" {\n timout \"5s\"\n}\n", []string{`mcp "a"`, `"timout"`}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseKDLConfig(tt.config, SourceUser)
			require.Error(t, err)
			for _, want := range tt.want {
				assert.ErrorContains(t, err, want)
			}
			assert.NotContains(t, err.Error(), "sk-secret")
		})
	}
}

func TestLoad_LLMFromThreeFiles(t *testing.T) {
	home, project := t.TempDir(), t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	write := func(path, text string) {
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
	}
	write(UserConfigPath(), llmBlock)
	write(ProjectConfigPath(project), "llm {\n provider \"openai\" {\n base_url \"https://proxy.example/v1\"\n }\n agent \"plain\" {\n model \"m\"\n }\n}\n")
	write(LocalConfigPath(project), "llm {\n provider \"mine\" {\n base_url \"http://127.0.0.1:1/v1\"\n }\n}\n")

	cfg, err := Load(project)
	require.NoError(t, err)
	assert.Equal(t, []LLMProvider{
		{Name: "mine", BaseURL: "http://127.0.0.1:1/v1"},
		{Name: "openai", BaseURL: "https://proxy.example/v1"}, // the user's key stays with the user's address
		{Name: "local", BaseURL: "http://localhost:11434/v1"},
	}, cfg.LLM.Providers)
	assert.Equal(t, "m", cfg.LLM.Agents["plain"].Model)
	assert.Equal(t, "tiny", cfg.LLM.Agents["triage"].Model)
}

func TestAddAndRemoveMCP_KeepTheLLMBlock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.kdl")
	require.NoError(t, os.WriteFile(path, []byte(llmBlock), 0o600))
	require.NoError(t, AddMCPToFile(path, "files", "files-mcp", nil))
	require.NoError(t, RemoveMCPFromFile(path, "files"))
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(data), llmBlock)
}
