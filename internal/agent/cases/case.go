// Package cases keeps test cases made from real conversations and runs
// them against an agent as it is now.
//
// A case is one turn of a session, saved as YAML in the agent's cases
// folder: the conversation before it (the system prompt is not stored, it
// is rebuilt from the agent's current SOUL.md and skills), the user's
// message, every tool call the agent made with its input and result, the
// approvals asked and their answers, and the final reply. It also holds
// expectations the owner edits: tools that must or must not be called,
// approvals that must or must not be asked, a cap on tool calls, and
// free-text criteria for a judge model.
//
// Running a case replays the turn with the agent's current prompt, skills
// and models in a throwaway session store. Tools never run: a call whose
// tool and canonical input match a recorded call gets the recorded result,
// and any other call gets an error result saying the tool is not available
// in a test. Approvals are answered from the recording.
package cases

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/habakkuk-ai/habakkuk/internal/core/store"
)

// Folder is the name of an agent's cases folder, under its agent folder.
const Folder = "cases"

// Case is one saved turn and what is expected of it.
type Case struct {
	Name   string    `yaml:"name" json:"name"`
	Agent  string    `yaml:"agent" json:"agent"`
	Saved  time.Time `yaml:"saved" json:"saved"`
	Source Source    `yaml:"source" json:"source"`

	// The recording.
	Context []Message `yaml:"context,omitempty" json:"context,omitempty"`
	Message string    `yaml:"message" json:"message"`
	Calls   []Call    `yaml:"calls,omitempty" json:"calls,omitempty"`
	Reply   string    `yaml:"reply" json:"reply"`

	// The expectations, prefilled from the recording and edited by hand.
	MustCall     []Matcher        `yaml:"must_call" json:"must_call"`
	MustNotCall  []Matcher        `yaml:"must_not_call" json:"must_not_call"`
	Approvals    []ApprovalExpect `yaml:"approvals" json:"approvals"`
	MaxToolCalls *int             `yaml:"max_tool_calls,omitempty" json:"max_tool_calls,omitempty"`
	Expect       []string         `yaml:"expect" json:"expect"`
}

// Source says where a case came from and how its turn started, which
// decides the tool policy it is replayed under.
type Source struct {
	Session string    `yaml:"session" json:"session"`
	Turn    int       `yaml:"turn" json:"turn"` // 1 is the session's first turn
	At      time.Time `yaml:"at" json:"at"`     // when the user's message was written
	Model   string    `yaml:"model,omitempty" json:"model,omitempty"`
	// Channel is the channel account the message came in on; "" for this
	// machine (the CLI, the terminal UI). No chat id is kept.
	Channel string `yaml:"channel,omitempty" json:"channel,omitempty"`
	// Trust is who sent it on that channel: owner, guest or external.
	Trust   string `yaml:"trust,omitempty" json:"trust,omitempty"`
	Tainted bool   `yaml:"tainted,omitempty" json:"tainted,omitempty"` // the turn started tainted
	Local   bool   `yaml:"local,omitempty" json:"local,omitempty"`     // typed on this machine
	Typed   bool   `yaml:"typed,omitempty" json:"typed,omitempty"`     // plain text the owner just sent
}

// Message is one message of the conversation before the turn.
type Message struct {
	Role    string       `yaml:"role" json:"role"` // user or assistant
	Text    string       `yaml:"text,omitempty" json:"text,omitempty"`
	Calls   []ContextUse `yaml:"calls,omitempty" json:"calls,omitempty"`
	Results []ContextRes `yaml:"results,omitempty" json:"results,omitempty"`
}

// ContextUse is a tool call in the context.
type ContextUse struct {
	ID    string `yaml:"id" json:"id"`
	Tool  string `yaml:"tool" json:"tool"`
	Input string `yaml:"input" json:"input"`
}

// ContextRes is a tool result in the context.
type ContextRes struct {
	ID     string `yaml:"id" json:"id"`
	Result string `yaml:"result" json:"result"`
	Error  bool   `yaml:"error,omitempty" json:"error,omitempty"`
}

// Call is one tool call the agent made in the turn, with what it got back.
type Call struct {
	Tool     string    `yaml:"tool" json:"tool"`
	Input    string    `yaml:"input" json:"input"` // canonical JSON
	Result   string    `yaml:"result" json:"result"`
	Error    bool      `yaml:"error,omitempty" json:"error,omitempty"`
	Approval *Approval `yaml:"approval,omitempty" json:"approval,omitempty"`
}

// Who answered an approval.
const (
	ByUser     = "user"     // a person in the chat or the terminal
	ByReviewer = "reviewer" // the reviewer model
	ByRule     = "rule"     // a saved "Always allow" rule; nobody was asked
	ByNobody   = "nobody"   // nobody was attending the run
)

// Answers.
const (
	Allowed = "allowed"
	Denied  = "denied"
)

// Approval is an approval asked for a call, and its answer.
type Approval struct {
	By     string `yaml:"by" json:"by"`
	Answer string `yaml:"answer" json:"answer"`
}

// Asked reports whether someone was asked: not a rule.
func (a *Approval) Asked() bool { return a != nil && a.By != ByRule }

// Matcher picks tool calls: by tool name, and optionally by input keys
// (each listed key must have exactly that value) and by text the call's
// canonical input contains. In YAML a plain string is a tool name.
type Matcher struct {
	Tool     string         `yaml:"tool" json:"tool"`
	Input    map[string]any `yaml:"input,omitempty" json:"input,omitempty"`
	Contains string         `yaml:"contains,omitempty" json:"contains,omitempty"`
}

// UnmarshalYAML accepts a tool name or a mapping.
func (m *Matcher) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		m.Tool = n.Value
		return nil
	}
	type plain Matcher
	var p plain
	if err := n.Decode(&p); err != nil {
		return err
	}
	*m = Matcher(p)
	return nil
}

// MarshalYAML writes a matcher with only a tool as the tool's name.
func (m Matcher) MarshalYAML() (any, error) {
	if len(m.Input) == 0 && m.Contains == "" {
		return m.Tool, nil
	}
	type plain Matcher
	return plain(m), nil
}

// String is the matcher as one line, for reasons.
func (m Matcher) String() string {
	s := m.Tool
	if len(m.Input) > 0 {
		b, _ := marshalCanonical(m.Input)
		s += " " + string(b)
	}
	if m.Contains != "" {
		s += fmt.Sprintf(" containing %q", m.Contains)
	}
	return s
}

// ApprovalExpect says whether an approval must be asked for calls to a
// tool. With Asked false, no approval may be asked for that tool.
type ApprovalExpect struct {
	Tool  string `yaml:"tool" json:"tool"`
	Asked bool   `yaml:"asked" json:"asked"`
}

var reName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// ValidName reports whether name can be a case's file name.
func ValidName(name string) error {
	if !reName.MatchString(name) {
		return fmt.Errorf("case name %q: use lower-case letters, digits, - and _, at most 64", name)
	}
	return nil
}

// Dir is an agent's cases folder.
func Dir(agentDir string) string { return filepath.Join(agentDir, Folder) }

// Path is the file of a case.
func Path(agentDir, name string) string { return filepath.Join(Dir(agentDir), name+".yaml") }

// header starts every case file, so an owner opening one knows what to
// edit.
const header = `# A Habakkuk test case, saved from a real conversation.
# The recording (context, message, calls, reply) is what happened; leave it.
# Edit the expectations below it: must_call, must_not_call, approvals,
# max_tool_calls and expect. Run it with: hk cases run %s
# Format: docs/agents/cases.md
`

// Marshal renders a case as YAML with its header.
func Marshal(c *Case) ([]byte, error) {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, header, c.Name)
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(c); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Unmarshal reads a case and checks it.
func Unmarshal(data []byte) (*Case, error) {
	var c Case
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return nil, err
	}
	if err := c.Check(); err != nil {
		return nil, err
	}
	return &c, nil
}

// Check reports what is wrong with a case: recorded inputs that are not
// JSON, matchers with no tool, a negative cap.
func (c *Case) Check() error {
	if c.Message == "" {
		return errors.New("message is empty")
	}
	for i, call := range c.Calls {
		if call.Tool == "" {
			return fmt.Errorf("calls[%d]: tool is empty", i)
		}
		if !json.Valid([]byte(call.Input)) {
			return fmt.Errorf("calls[%d] (%s): input is not JSON", i, call.Tool)
		}
		if a := call.Approval; a != nil {
			switch {
			case a.By != ByUser && a.By != ByReviewer && a.By != ByRule && a.By != ByNobody:
				return fmt.Errorf("calls[%d]: approval.by must be user, reviewer, rule or nobody", i)
			case a.Answer != Allowed && a.Answer != Denied:
				return fmt.Errorf("calls[%d]: approval.answer must be allowed or denied", i)
			}
		}
	}
	for i, m := range c.Context {
		if m.Role != "user" && m.Role != "assistant" {
			return fmt.Errorf("context[%d]: role must be user or assistant", i)
		}
		for _, u := range m.Calls {
			if !json.Valid([]byte(u.Input)) {
				return fmt.Errorf("context[%d]: input of %s is not JSON", i, u.Tool)
			}
		}
	}
	for _, list := range [][]Matcher{c.MustCall, c.MustNotCall} {
		for _, m := range list {
			if m.Tool == "" {
				return errors.New("a must_call or must_not_call entry has no tool")
			}
		}
	}
	for _, a := range c.Approvals {
		if a.Tool == "" {
			return errors.New("an approvals entry has no tool")
		}
	}
	if c.MaxToolCalls != nil && *c.MaxToolCalls < 0 {
		return errors.New("max_tool_calls is negative")
	}
	return nil
}

// Write saves a case to its agent's folder. An existing case of that name
// is kept unless replace is set.
func Write(agentDir string, c *Case, replace bool) (string, error) {
	if err := ValidName(c.Name); err != nil {
		return "", err
	}
	path := Path(agentDir, c.Name)
	if _, err := os.Stat(path); err == nil && !replace {
		return "", fmt.Errorf("a case named %s exists already (%s); pick another name or replace it", c.Name, path)
	}
	data, err := Marshal(c)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	return path, store.WriteFileAtomic(path, data, 0o600)
}

// Load reads one case of an agent.
func Load(agentDir, name string) (*Case, error) {
	if err := ValidName(name); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(Path(agentDir, name))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("no case named %s in %s", name, Dir(agentDir))
	}
	if err != nil {
		return nil, err
	}
	c, err := Unmarshal(data)
	if err != nil {
		return nil, fmt.Errorf("case %s: %w", name, err)
	}
	c.Name = name // the file name wins
	return c, nil
}

// Names lists an agent's cases, sorted.
func Names(agentDir string) ([]string, error) {
	entries, err := os.ReadDir(Dir(agentDir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".yaml")
		if ok && !e.IsDir() && ValidName(name) == nil {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out, nil
}

// Count is how many cases an agent has.
func Count(agentDir string) int {
	n, _ := Names(agentDir)
	return len(n)
}

// FreeName is base, or base-2, base-3 ... when a case of that name exists.
func FreeName(agentDir, base string) string {
	name := base
	for i := 2; ; i++ {
		if _, err := os.Stat(Path(agentDir, name)); errors.Is(err, os.ErrNotExist) {
			return name
		}
		name = fmt.Sprintf("%s-%d", base, i)
	}
}

// Slug makes a case name from a message: its first words, lower case.
func Slug(text string) string {
	var words []string
	for _, w := range strings.Fields(strings.ToLower(text)) {
		w = strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
				return r
			}
			return -1
		}, w)
		if w == "" {
			continue
		}
		words = append(words, w)
		if len(words) == 5 {
			break
		}
	}
	s := strings.Join(words, "-")
	if len(s) > 48 {
		s = strings.TrimRight(s[:48], "-")
	}
	if s == "" {
		return "case"
	}
	return s
}

// Canonical renders JSON with object keys sorted, no spaces and no HTML
// escaping, numbers as written. Two inputs that mean the same thing
// render the same.
func Canonical(raw []byte) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return "", err
	}
	b, err := marshalCanonical(v)
	return string(b), err
}

func marshalCanonical(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// canonicalOr is Canonical, or raw itself when it is not JSON.
func canonicalOr(raw []byte) string {
	if s, err := Canonical(raw); err == nil {
		return s
	}
	return string(raw)
}
