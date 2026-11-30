package bot

import (
	"regexp"
	"testing"
)

var (
	latin    = regexp.MustCompile(`^[a-z0-9]+$`)
	cyrillic = regexp.MustCompile(`^[а-яё0-9]+$`)
)

// Every command is reachable by an English and by a Russian name. Add both whenever a command is added.
func TestEveryCommandHasEnglishAndRussianAliases(t *testing.T) {
	en, ru := map[string]bool{}, map[string]bool{}
	commands := map[string]bool{}
	for alias, cmd := range aliases {
		commands[cmd] = true
		switch {
		case latin.MatchString(alias):
			en[cmd] = true
		case cyrillic.MatchString(alias):
			ru[cmd] = true
		default:
			t.Errorf("alias %q is neither plain English nor plain Russian", alias)
		}
	}
	for cmd := range commands {
		if !en[cmd] {
			t.Errorf("command %q has no English alias", cmd)
		}
		if !ru[cmd] {
			t.Errorf("command %q has no Russian alias", cmd)
		}
	}
	if len(commands) < 9 {
		t.Errorf("only %d commands found, the alias table looks broken", len(commands))
	}
}

// The command names the bot's code switches on must all be in the table, so none is unreachable.
func TestEveryHandledCommandIsInTheAliasTable(t *testing.T) {
	handled := []string{"skip", "stay", "next", "pl", "votes", "now", "voting", "help", "forceskip", "skipcredits", "queue", "goto", "master"}
	have := map[string]bool{}
	for _, cmd := range aliases {
		have[cmd] = true
	}
	for _, cmd := range handled {
		if !have[cmd] {
			t.Errorf("command %q has no alias at all", cmd)
		}
	}
}
