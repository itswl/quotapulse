package mcp_test

import (
	"strings"
	"testing"

	"github.com/itswl/quotapulse/internal/core"
	"github.com/itswl/quotapulse/internal/store"
)

// An agent works QuotaPulse through MCP the way the catalog says: what it
// may only propose is offered as such and asks the person; a change can be
// rehearsed; a refusal says what to do instead; and whatever it does is
// written down as done through MCP.
func TestAnAgentWorksThroughMCP(t *testing.T) {
	w := newWorld(t)
	session := w.connectWith(w.key("bot", []string{core.ScopeRead, core.ScopeAct}, []string{core.ScopeAdmin}))

	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range listed.Tools {
		switch tool.Name {
		case "update_settings":
			if !strings.Contains(tool.Description, "You may only propose this") {
				t.Errorf("update_settings does not say it is a proposal: %q", tool.Description)
			}
		case "add_date":
			if strings.Contains(tool.Description, "only propose") {
				t.Errorf("add_date is held directly: %q", tool.Description)
			}
		case "approve_proposal":
			t.Error("an agent is offered approve_proposal")
		}
	}

	me, result := call[struct {
		Kind   string
		Grants struct {
			Direct     []string
			ByProposal []string `json:"by_proposal"`
		}
	}](t, session, "whoami", nil)
	if result.IsError || me.Kind != "agent" || strings.Join(me.Grants.ByProposal, ",") != "ingest,admin" {
		t.Fatalf("whoami = %+v %s", me, errorText(result))
	}

	proposed, result := call[struct {
		Proposed bool
		Proposal struct{ State, Would string }
	}](t, session, "update_settings", map[string]any{"timezone": "Asia/Tokyo", "reason": "the user moved"})
	if result.IsError || !proposed.Proposed || proposed.Proposal.State != "pending" || proposed.Proposal.Would == "" {
		t.Fatalf("a proposal = %+v %s", proposed, errorText(result))
	}
	if s, _ := w.engine.Settings(ctx); s.Timezone != "Asia/Shanghai" {
		t.Fatal("proposing changed the settings")
	}

	added, result := call[struct{ Date struct{ ID string } }](t, session, "add_date", map[string]any{"title": "Rent", "freq": "monthly", "day": 1})
	if result.IsError {
		t.Fatalf("add_date: %s", errorText(result))
	}
	rehearsed, result := call[struct {
		DryRun  bool `json:"dry_run"`
		Changes []struct{ Field string }
	}](t, session, "update_date", map[string]any{"date": added.Date.ID, "title": "House rent", "dry_run": true})
	if result.IsError || !rehearsed.DryRun || len(rehearsed.Changes) == 0 {
		t.Fatalf("a dry run = %+v %s", rehearsed, errorText(result))
	}
	if all, _ := w.engine.Reminders(ctx, "en"); all[0].Title != "Rent" {
		t.Fatal("a dry run renamed the date")
	}

	// Reading what needs admin cannot be proposed: it is not offered.
	if !refused(t, session, "get_system", nil) {
		t.Fatal("an agent without admin read the system")
	}
	_, result = call[struct{}](t, session, "complete_date", map[string]any{"date": "Nothing"})
	if text := errorText(result); !result.IsError || !strings.Contains(text, `there is no date "Nothing"`) || !strings.Contains(text, "list_dates") {
		t.Fatalf("a refusal says what to do instead: %q", text)
	}

	events, err := w.engine.Events(ctx, store.EventFilter{Types: []string{"date."}, Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Actor.Name != "bot" || events[0].Actor.Via != core.ViaMCP {
		t.Fatalf("log = %+v", events)
	}
}
