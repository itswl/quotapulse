package bundle

import (
	"database/sql"
	"testing"

	"github.com/itswl/quotapulse/internal/core"
)

// A channel whose settings cannot be read exports without them: an empty
// config would look like a channel that needs nothing, and import would
// create exactly that.
func TestAChannelWhoseSettingsCannotBeReadIsExportedWithoutThem(t *testing.T) {
	source := newEngine(t)
	channel := core.Channel{Name: "Telegram", Type: "telegram", Enabled: true, Config: map[string]string{"bot_token": "t", "chat_id": "1"}}
	must(t, source.Store().CreateChannel(ctx, &channel, now))

	// Damaged in place: what is stored no longer opens.
	db, err := sql.Open("sqlite", source.Store().Path())
	must(t, err)
	defer db.Close()
	_, err = db.Exec("UPDATE channels SET config = ?", []byte("v1:not-a-sealed-value"))
	must(t, err)

	full, err := Export(ctx, source, ExportOptions{Secrets: true})
	must(t, err)
	if len(full.Channels) != 1 || full.Channels[0].Config != nil {
		t.Fatalf("exported channels = %+v", full.Channels)
	}
}
