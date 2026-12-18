package config

import (
	"fmt"
	"strings"
)

// Report modes for an agent's home chat (Agent.ReportHome).
const (
	ReportHomeOff     = "off"
	ReportHomeResults = "results"
	ReportHomeAll     = "all"
)

// applyHomeDefaults reports results to a home chat unless told otherwise.
func (c *Config) applyHomeDefaults() {
	for _, a := range c.Agents {
		if a != nil && a.Home != "" && a.ReportHome == "" {
			a.ReportHome = ReportHomeResults
		}
	}
}

// validateHomes checks that each agent's home chat names a configured
// channel and that its report mode is known.
func (c *Config) validateHomes() []error {
	var errs []error
	for _, name := range c.AgentNames() {
		a := c.Agents[name]
		if a == nil {
			continue
		}
		switch a.ReportHome {
		case "", ReportHomeOff:
		case ReportHomeResults, ReportHomeAll:
			if a.Home == "" {
				errs = append(errs, fmt.Errorf("agent %s: report_home %s needs home: CHANNEL:CONVERSATION, the chat to report to", name, a.ReportHome))
			}
		default:
			errs = append(errs, fmt.Errorf("agent %s: report_home %q must be off, results or all", name, a.ReportHome))
		}
		errs = append(errs, c.validateChats(name, a)...)
		if a.Home == "" {
			continue
		}
		account, ok := HomeChannel(a.Home)
		if !ok {
			errs = append(errs, fmt.Errorf("agent %s: home %q: want CHANNEL:CONVERSATION or CHANNEL:CONVERSATION:THREAD (e.g. wagent:creator)", name, a.Home))
			continue
		}
		if c.Channels[account] == nil {
			errs = append(errs, fmt.Errorf("agent %s: home %q names channel %q, which is not configured (add it under channels)", name, a.Home, account))
		}
	}
	return errs
}

// HomeChannel returns the channel account of a home target, read the way
// `hk send` reads CHANNEL:CONVERSATION[:THREAD].
func HomeChannel(home string) (string, bool) {
	account, rest, ok := strings.Cut(home, ":")
	conv, _, _ := strings.Cut(rest, ":")
	if !ok || account == "" || conv == "" {
		return "", false
	}
	return account, true
}

// validateChats checks an agent's message_chat targets: each has a short
// name and names a configured messaging channel.
func (c *Config) validateChats(name string, a *Agent) []error {
	var errs []error
	for _, chat := range sortedKeys(a.Chats) {
		target := a.Chats[chat]
		if !validChatName(chat) {
			errs = append(errs, fmt.Errorf("agent %s: chats: name %q must be letters, digits, - or _ (at most 40)", name, chat))
			continue
		}
		account, ok := HomeChannel(target)
		if !ok {
			errs = append(errs, fmt.Errorf("agent %s: chats.%s %q: want CHANNEL:CONVERSATION or CHANNEL:CONVERSATION:THREAD (e.g. whatsapp:120363012345678901@g.us)", name, chat, target))
			continue
		}
		ch := c.Channels[account]
		switch {
		case ch == nil:
			errs = append(errs, fmt.Errorf("agent %s: chats.%s %q names channel %q, which is not configured (add it under channels)", name, chat, target, account))
		case !ch.MessagingChannel():
			errs = append(errs, fmt.Errorf("agent %s: chats.%s %q names channel %q, a %s channel, which cannot post to other chats", name, chat, target, account, ch.Type))
		}
	}
	return errs
}

func validChatName(s string) bool {
	if s == "" || len(s) > 40 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}
