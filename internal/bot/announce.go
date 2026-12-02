package bot

import (
	"context"
	"fmt"
	"regexp"
	"time"
)

// episodeTitle matches the S01E02 marker of a series episode in an Item's title.
var episodeTitle = regexp.MustCompile(`\bS\d{1,2}E\d{1,3}\b`)

// announce says in the chat what happens on the Channel: what starts, and how votes go.
func (b *Bot) announce(ctx context.Context) {
	b.playlist = b.api.CurrentPlaylist(ctx) // a bot restart is not a playlist change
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
		// a movie is always announced, an episode only when its playlist is a new one
		name := b.api.CurrentPlaylist(ctx)
		if name != "" && b.playlist != "" && name != b.playlist && !b.api.PlaylistHas(ctx, name, ev.Item.ID) {
			name = b.playlist // the rotation already moved on, but this Item is still from the old playlist
		}
		changed := name != "" && name != b.playlist
		if name != "" {
			b.playlist = name
		}
		if episodeTitle.MatchString(ev.Item.Title) && name != "" && !changed {
			return ""
		}
		line := "Сейчас играет: " + ev.Item.Title
		if changed {
			line = "Плейлист " + name + ". " + line
		}
		return line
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
