package config

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/habakkuk-ai/habakkuk/internal/config/yamledit"
)

// AddProvider adds a provider to config.yaml when it has none of that
// name: a preset (anthropic, openai, openrouter...) by its own name, or a
// subscription login (auth: chatgpt or copilot). It reports whether it
// added one. The dashboard's Settings → Models page uses it when someone
// connects a provider the config does not name yet.
func AddProvider(home, name, login string) (bool, error) {
	added := false
	_, err := editConfig(home, func(root *yaml.Node) error {
		provs := yamledit.EnsureMap(root, "providers", "")
		if yamledit.Get(provs, name) != nil {
			return nil
		}
		var p *yaml.Node
		switch {
		case login != "":
			if login != AuthChatGPT && login != AuthCopilot {
				return fmt.Errorf("unknown login %q", login)
			}
			p = yamledit.FlowMap([]string{"auth"}, map[string]string{"auth": login})
		default:
			if pr, ok := Presets[strings.ToLower(name)]; !ok || pr.Name != name {
				return fmt.Errorf("%q is not a provider Habakkuk knows by name", name)
			}
			p = yamledit.FlowMap([]string{"preset"}, map[string]string{"preset": name})
		}
		yamledit.Set(provs, name, p, "added from the dashboard")
		added = true
		return nil
	})
	return added, err
}

// SetAllAgentModels gives every agent the same main model and backup
// models, in one edit. An empty model keeps each agent's own; nil
// fallbacks keep each agent's own backups.
func SetAllAgentModels(home, model string, fallbacks *[]string) (*Config, error) {
	return editConfig(home, func(root *yaml.Node) error {
		agents := yamledit.Get(root, "agents")
		if agents == nil || agents.Kind != yaml.MappingNode || len(agents.Content) == 0 {
			return fmt.Errorf("config.yaml has no agents")
		}
		var m *string
		if strings.TrimSpace(model) != "" {
			m = &model
		}
		for i := 0; i+1 < len(agents.Content); i += 2 {
			a := agents.Content[i+1]
			if a.Kind != yaml.MappingNode {
				continue
			}
			a.Style = 0
			setStr(a, "model", m)
			setList(a, "fallbacks", fallbacks)
		}
		return nil
	})
}
