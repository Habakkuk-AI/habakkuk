package config

import (
	"slices"
	"testing"
)

func TestAddProviderByPresetAndLogin(t *testing.T) {
	home := teamHome(t)
	added, err := AddProvider(home, "openrouter", "")
	if err != nil || !added {
		t.Fatalf("AddProvider = %v, %v", added, err)
	}
	if again, err := AddProvider(home, "openrouter", ""); err != nil || again {
		t.Fatalf("second AddProvider = %v, %v", again, err)
	}
	if _, err := AddProvider(home, "chatgpt", AuthChatGPT); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(home)
	if err != nil {
		t.Fatal(err)
	}
	or := cfg.Providers["openrouter"]
	if or == nil || or.Type != TypeOpenAI || or.BaseURL != "https://openrouter.ai/api/v1" || !slices.Equal(or.KeysEnv, []string{"OPENROUTER_API_KEY"}) {
		t.Fatalf("openrouter = %+v", or)
	}
	if c := cfg.Providers["chatgpt"]; c == nil || c.Auth != AuthChatGPT || c.Type != TypeResponses {
		t.Fatalf("chatgpt = %+v", c)
	}
	if cfg.Providers["fake"] == nil {
		t.Fatal("the existing provider was lost")
	}
	if _, err := AddProvider(home, "not-a-preset", ""); err == nil {
		t.Fatal("an unknown provider was added")
	}
}

func TestSetAllAgentModels(t *testing.T) {
	home := teamHome(t)
	fb := []string{"fake/small"}
	cfg, err := SetAllAgentModels(home, "fake/big", &fb)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"habakkuk", "sales"} {
		a := cfg.Agents[name]
		if a.Model != "fake/big" || !slices.Equal(a.Fallbacks, fb) {
			t.Errorf("%s = %s %v", name, a.Model, a.Fallbacks)
		}
	}
	if cfg.Agents["sales"].Budget == nil {
		t.Error("other settings were lost")
	}
	if _, err := SetAllAgentModels(home, "nowhere/model", nil); err == nil {
		t.Fatal("a model on an unknown provider was saved")
	}
}
