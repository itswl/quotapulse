package engine

import (
	"context"
	"errors"
	"testing"

	"github.com/itswl/quotapulse/internal/core"
	"github.com/itswl/quotapulse/internal/notify"
)

// A channel whose saved settings cannot be decrypted is not tried: the
// failure is permanent, and says what to do, rather than a confusing
// complaint about an empty setting.
func TestNothingIsSentThroughAChannelWhoseSettingsCannotBeRead(t *testing.T) {
	w := newWorld(t)
	channel := core.Channel{Name: "Telegram", Type: "telegram", Unreadable: true}
	err := w.e.send(context.Background(), channel, notify.Message{Event: "test", Title: "t", Body: "b"})
	var permanent *notify.PermanentError
	if !errors.As(err, &permanent) {
		t.Fatalf("a channel with unreadable settings: %v", err)
	}
	if permanent.Reason == "" || permanent.Gone {
		t.Fatalf("the failure should say what to do and not mean the destination is gone: %+v", permanent)
	}
}
