package bot

import (
	"context"
	"fmt"
	"time"
)

// announce says in the chat what happens on the Channel: what starts, and how votes go.
func (b *Bot) announce(ctx context.Context) {
	for ctx.Err() == nil {
		b.api.Events(ctx, func(ev Event) {
			if text := b.lineFor(ctx, ev); text != "" {
				b.chat.Say(ctx, text)
			}
		})
		select { // the runner restarted or the link dropped: try again
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}

// lineFor turns an event into a chat line, or "" when it is not worth one.
func (b *Bot) lineFor(ctx context.Context, ev Event) string {
	switch {
	case ev.Type == "started" && ev.Item != nil:
		return "Сейчас играет: " + ev.Item.Title
	case ev.Type == "credits_skipped":
		return "Титры пропущены"
	case ev.Type == "vote" && ev.Vote != nil:
		v := ev.Vote
		switch {
		case v.Kind == "skip" && v.Action == "passed" && v.Skipped:
			return fmt.Sprintf("Голосование за пропуск прошло (%d за, шанс %.0f%%): пропускаем", v.For, v.Chance*100)
		case v.Kind == "skip" && v.Action == "passed":
			return fmt.Sprintf("Голосование за пропуск прошло (%d за), но шанс %.0f%% не сработал: смотрим дальше", v.For, v.Chance*100)
		case v.Kind == "next" && v.Action == "opened":
			line, err := b.api.VotesLine(ctx)
			if err != nil {
				return ""
			}
			return "Выбираем следующий фильм. " + line
		case v.Kind == "next" && v.Action == "winner":
			return "Следующим будет: " + v.Winner
		case v.Kind == "playlist" && v.Action == "opened":
			line, err := b.api.VotesLine(ctx)
			if err != nil {
				return ""
			}
			return "Голосование за плейлист. " + line
		case v.Kind == "playlist" && v.Action == "winner" && v.Winner != "":
			return "Выбран плейлист: " + v.Winner
		}
	}
	return ""
}
