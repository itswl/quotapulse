package engine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/itswl/quotapulse/internal/core"
	"github.com/itswl/quotapulse/internal/store"
)

func (w *world) agent(name string, kind string, scopes ...string) NewAgent {
	w.t.Helper()
	a, err := w.e.CreateAgent(ctx, AgentInput{Name: &name, Kind: &kind, Scopes: &scopes})
	w.must(err)
	return a
}

// agentChannel is a webhook that wakes an agent.
func (w *world) agentChannel(name, agentID string, hook *fakeHook) ChannelView {
	w.t.Helper()
	kind := "webhook"
	view, err := w.e.CreateChannel(ctx, ChannelInput{Name: &name, Type: &kind, AgentID: &agentID,
		Config: map[string]string{"url": hook.srv.URL}}, "zh")
	w.must(err)
	return view
}

// low opens a warning — not critical — on a fresh pushed meter: at a steady
// pace it runs out in about four days, inside the seven-day lead.
func (w *world) low(key string) core.Meter {
	w.t.Helper()
	m := w.seed(key, core.Balance, "CNY", 48, 40, func(int) float64 { return 0.4 })
	w.push(key, 40)
	return m
}

// expectStart checks that exactly these messages arrived, by how their
// titles start.
func expectStart(t *testing.T, got []hookMessage, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d messages %q, want %d", len(got), titles(got), len(want))
	}
	for i := range want {
		if !strings.HasPrefix(got[i].Title, want[i]) {
			t.Errorf("message %d: got %q, want it to start %q", i, got[i].Title, want[i])
		}
	}
}

// responder makes an agent with a channel of its own answer first.
func (w *world) responder(hold int) (NewAgent, *fakeHook) {
	w.t.Helper()
	bot := w.agent("ops-bot", core.AgentKindAgent, core.ScopeRead, core.ScopeAct)
	hook := newHook(w.t)
	w.agentChannel("bot-hook", bot.ID, hook)
	w.settings(func(s *core.Settings) { s.Responder = core.Responder{Agent: bot.ID, HoldMinutes: hold} })
	return bot, hook
}

func (w *world) heldFor(channelID string) core.Delivery {
	w.t.Helper()
	for _, d := range w.deliveries() {
		if d.ChannelID == channelID {
			return d
		}
	}
	w.t.Fatalf("nothing was queued for %s", channelID)
	return core.Delivery{}
}

func (w *world) events() []core.Event {
	w.t.Helper()
	events, err := w.store.Events(ctx, store.EventFilter{Forward: true, Limit: 500})
	w.must(err)
	return events
}

func types(events []core.Event) string {
	var out []string
	for _, e := range events {
		out = append(out, e.Type)
	}
	return strings.Join(out, " ")
}

func TestTheResponderAnswersFirstAndSparesThePerson(t *testing.T) {
	w := newWorld(t)
	bot, botHook := w.responder(15)
	w.low("wallet")

	open := w.open()
	if len(open) != 1 || open[0].Assignee == nil || open[0].Assignee.ID != bot.ID || open[0].Severity != core.Warning {
		t.Fatalf("open = %+v", open)
	}
	// The agent hears at once; the person's message waits for it.
	w.e.Dispatch(ctx)
	if got := botHook.take(); len(got) != 1 || got[0].Event != core.EventOpened {
		t.Fatalf("the responder heard %+v", got)
	}
	expect(t, w.hook.take())
	held := w.heldFor(w.ops.ID)
	if held.HeldFor != bot.ID || held.Status != core.DeliveryPending || !held.NotBefore.Equal(w.now.Add(15*time.Minute).UTC()) {
		t.Fatalf("the person's message = %+v", held)
	}

	// It deals with it and says so: nobody is woken.
	_, err := w.e.Ack(ctx, open[0].ID, true, bot.Actor(core.ViaMCP))
	w.must(err)
	w.advance(20 * time.Minute)
	expect(t, w.dispatch())
	held = w.heldFor(w.ops.ID)
	if held.Status != core.DeliveryDropped || !strings.Contains(held.LastError, "handled by ops-bot") {
		t.Fatalf("after the agent dealt with it = %+v", held)
	}
	inc, _ := w.store.Incident(ctx, open[0].ID)
	if inc.AckedBy == nil || inc.AckedBy.ID != bot.ID || inc.AckedBy.Via != "" {
		t.Fatalf("acked by %+v", inc.AckedBy)
	}
	if got := types(w.events()); got != "incident.opened incident.assigned" {
		t.Errorf("log = %s", got)
	}
}

func TestWhenTheResponderDoesNothingThePersonHearsAfterTheHold(t *testing.T) {
	w := newWorld(t)
	w.responder(15)
	w.low("wallet")
	expect(t, w.dispatch())
	w.advance(14 * time.Minute)
	expect(t, w.dispatch())
	w.advance(2 * time.Minute)
	expectStart(t, w.dispatch(), "余额约")
}

func TestCriticalNewsNeverWaitsForTheResponder(t *testing.T) {
	w := newWorld(t)
	bot, _ := w.responder(30)
	w.empty("wallet")
	expect(t, w.dispatch(), "余额已用尽 · wallet")
	if d := w.heldFor(w.ops.ID); d.HeldFor != "" {
		t.Fatalf("critical news was held: %+v", d)
	}
	// It is still the responder's to deal with.
	if open := w.open(); open[0].Assignee == nil || open[0].Assignee.ID != bot.ID {
		t.Fatalf("open = %+v", open)
	}
}

func TestADateIsThePersonsOwn(t *testing.T) {
	w := newWorld(t)
	w.responder(15)
	w.birthday(0)
	w.remind()
	for _, inc := range w.open() {
		if inc.Kind == core.IncidentDue && inc.Assignee != nil {
			t.Fatalf("a birthday went to the responder: %+v", inc)
		}
	}
}

func TestHandingOverTellsThePersonAtOnceWithTheNote(t *testing.T) {
	w := newWorld(t)
	bot, botHook := w.responder(30)
	w.low("wallet")
	w.e.Dispatch(ctx)
	botHook.take()
	expect(t, w.hook.take())
	id := w.open()[0].ID

	if _, err := w.e.HandOver(ctx, id, bot.Actor(core.ViaMCP), "  "); !IsInvalid(err) {
		t.Fatalf("a hand-over without a note: %v", err)
	}
	inc, err := w.e.HandOver(ctx, id, bot.Actor(core.ViaMCP), "the top-up needs your card")
	w.must(err)
	if inc.Assignee == nil || !inc.Assignee.IsPerson() {
		t.Fatalf("assignee = %+v", inc.Assignee)
	}
	got := w.dispatch()
	expectStart(t, got, "ops-bot 转交给你：余额约")
	contains(t, got[0].Text, "「the top-up needs your card」")
	if !strings.HasSuffix(got[0].Link, "/incidents/"+id) {
		t.Errorf("a hand-over links to the incident: %q", got[0].Link)
	}
	// What was held back for the agent is gone, not sent as well.
	w.advance(time.Hour)
	expect(t, w.dispatch())
	if got := botHook.take(); len(got) != 0 {
		t.Errorf("the agent was told of its own hand-over: %+v", got)
	}
}

func TestAssigningToAnAgentWakesItOnItsOwnChannel(t *testing.T) {
	w := newWorld(t)
	bot := w.agent("ops-bot", core.AgentKindAgent, core.ScopeRead, core.ScopeAct)
	botHook := newHook(t)
	w.agentChannel("bot-hook", bot.ID, botHook)
	script := w.agent("reporter", core.AgentKindIntegration, core.ScopeIngest)
	w.low("wallet")
	expectStart(t, w.dispatch(), "余额约")
	botHook.take()
	id := w.open()[0].ID

	if _, err := w.e.Assign(ctx, id, script.Actor(""), core.Owner(core.ViaDashboard), ""); !IsInvalid(err) {
		t.Fatalf("an integration was given an incident: %v", err)
	}
	inc, err := w.e.Assign(ctx, id, bot.Actor(""), core.Owner(core.ViaDashboard), "please top it up")
	w.must(err)
	if inc.Assignee == nil || inc.Assignee.ID != bot.ID || inc.AssignedAt == nil {
		t.Fatalf("assignee = %+v", inc.Assignee)
	}
	w.e.Dispatch(ctx)
	got := botHook.take()
	if len(got) != 1 || got[0].Event != core.EventAssigned || !strings.HasPrefix(got[0].Title, "已交给 ops-bot：") {
		t.Fatalf("the agent was told %+v", got)
	}
	contains(t, got[0].Text, "please top it up")
	expect(t, w.hook.take())

	// Taking its own incident does not wake it.
	_, err = w.e.Assign(ctx, id, bot.Actor(""), bot.Actor(core.ViaMCP), "")
	w.must(err)
	w.e.Dispatch(ctx)
	if got := botHook.take(); len(got) != 0 {
		t.Errorf("woken by its own hand: %+v", got)
	}
	// Nobody.
	inc, err = w.e.Assign(ctx, id, core.Actor{}, core.Owner(core.ViaDashboard), "")
	w.must(err)
	if inc.Assignee != nil || inc.AssignedAt != nil {
		t.Fatalf("assignee = %+v", inc.Assignee)
	}
}

func TestAnApprovalAsksThePersonAndClosesQuietly(t *testing.T) {
	w := newWorld(t)
	bot := w.agent("ops-bot", core.AgentKindAgent, core.ScopeRead)
	p := core.Proposal{Op: "delete_account", Input: json.RawMessage(`{"account":"x"}`), Agent: bot.Actor("").Ref(), Reason: "unused for a year"}
	w.must(w.e.Propose(ctx, &p, ApprovalData{Op: "delete_account", Title: "Delete an account", TitleZH: "删除账户",
		Reason: "unused for a year", Subject: "OpenRouter", Changes: []string{"removed"}}))
	if p.ID == "" || p.State != core.ProposalPending || !p.ExpiresAt.Equal(w.now.UTC().Add(core.ProposalLife)) {
		t.Fatalf("proposal = %+v", p)
	}
	open := w.open()
	if len(open) != 1 || open[0].Kind != core.IncidentApproval || open[0].SubjectID != p.ID {
		t.Fatalf("open = %+v", open)
	}
	got := w.dispatch()
	expect(t, got, "ops-bot 请你批准：删除账户 · OpenRouter")
	contains(t, got[0].Text, "unused for a year")
	if !strings.HasSuffix(got[0].Link, "/incidents/"+open[0].ID) {
		t.Errorf("link = %q", got[0].Link)
	}

	w.must(w.e.Decide(ctx, &p, core.ProposalRejected, core.Owner(core.ViaDashboard), "keep it"))
	if len(w.open()) != 0 {
		t.Fatal("the approval stayed open")
	}
	expect(t, w.dispatch())
	stored, _ := w.e.Proposal(ctx, p.ID)
	if stored.State != core.ProposalRejected || stored.DecisionNote != "keep it" || stored.DecidedBy == nil || !stored.DecidedBy.IsPerson() {
		t.Fatalf("stored = %+v", stored)
	}
	if err := w.e.Decide(ctx, &stored, core.ProposalApproved, core.Owner(""), ""); !errors.Is(err, ErrDecided) {
		t.Fatalf("decided twice: %v", err)
	}
	// Read before the decision, decided after it: still only once.
	stale := p
	stale.State = core.ProposalPending
	if err := w.e.Decide(ctx, &stale, core.ProposalApproved, core.Owner(""), ""); !errors.Is(err, ErrDecided) || stale.State != core.ProposalRejected {
		t.Fatalf("a stale copy decided it again: %v, now %s", err, stale.State)
	}
}

func TestProposalsNobodyDecidesExpire(t *testing.T) {
	w := newWorld(t)
	bot := w.agent("ops-bot", core.AgentKindAgent, core.ScopeRead)
	p := core.Proposal{Op: "update_settings", Input: json.RawMessage(`{}`), Agent: bot.Actor("").Ref()}
	w.must(w.e.Propose(ctx, &p, ApprovalData{Op: "update_settings", Title: "Change settings"}))
	w.advance(6 * 24 * time.Hour)
	w.must(w.e.ExpireProposals(ctx))
	if got, _ := w.e.Proposal(ctx, p.ID); got.State != core.ProposalPending {
		t.Fatal("expired early")
	}
	w.advance(2 * 24 * time.Hour)
	w.must(w.e.ExpireProposals(ctx))
	if got, _ := w.e.Proposal(ctx, p.ID); got.State != core.ProposalExpired || got.DecidedBy == nil || got.DecidedBy.Kind != core.ActorSystem {
		t.Fatalf("proposal = %+v", got)
	}
	if len(w.open()) != 0 {
		t.Fatal("the approval stayed open")
	}
	if events := w.events(); events[len(events)-1].Type != core.EventProposalExpired {
		t.Errorf("log = %s", types(events))
	}
}

func TestARehearsalLeavesNoTrace(t *testing.T) {
	w := newWorld(t)
	m := w.seed("wallet", core.Balance, "CNY", 48, 40, func(int) float64 { return 0.1 })
	w.push("wallet", 40)
	before := len(w.events())
	saw := 0
	err := w.e.Rehearse(ctx, func(ctx context.Context) error {
		if _, err := w.e.UpdateMeter(ctx, m.ID, MeterInput{Rules: &core.Rules{Low: ptr(50.0)}}, "zh"); err != nil {
			return err
		}
		open, err := w.store.OpenIncidents(ctx)
		saw = len(open)
		return err
	})
	w.must(err)
	if saw != 1 {
		t.Fatalf("inside the rehearsal %d incidents opened, want 1", saw)
	}
	if len(w.open()) != 0 || len(w.deliveries()) != 0 || len(w.events()) != before {
		t.Fatalf("a rehearsal left %d incidents, %d deliveries, %d log entries", len(w.open()), len(w.deliveries()), len(w.events())-before)
	}
	expect(t, w.dispatch())
	if got, _ := w.store.Meter(ctx, m.ID); got.Rules.Low != nil {
		t.Fatal("a rehearsal changed the rules")
	}
}

func TestTheLogTellsAnIncidentsLife(t *testing.T) {
	w := newWorld(t)
	m := w.low("wallet")
	w.push("wallet", 0) // worse: empty
	w.must(w.e.DeleteMeter(ctx, m.ID))
	events := w.events()
	if got := types(events); got != "incident.opened incident.escalated incident.resolved" {
		t.Fatalf("log = %s", got)
	}
	for _, e := range events {
		if e.Actor.Kind != core.ActorSystem || e.IncidentID == "" || e.SubjectType != core.SubjectMeter || e.SubjectName != "wallet" {
			t.Errorf("entry = %+v", e)
		}
	}
	if from, _ := events[1].Data["from"].(map[string]any); from["severity"] != "warning" || events[1].Data["severity"] != "critical" {
		t.Errorf("escalated = %+v", events[1].Data)
	}
}

func TestRemovingAnAgentLetsGoOfItsWork(t *testing.T) {
	w := newWorld(t)
	bot, _ := w.responder(15)
	w.low("wallet")
	w.must(w.e.DeleteAgent(ctx, bot.ID))
	if open := w.open(); open[0].Assignee != nil {
		t.Fatalf("still owned by a removed agent: %+v", open[0].Assignee)
	}
	if s, _ := w.e.Settings(ctx); s.Responder.Agent != "" {
		t.Fatal("a removed agent still answers first")
	}
	channels, _ := w.store.Channels(ctx)
	for _, c := range channels {
		if c.Name == "bot-hook" && (c.AgentID != "" || c.Enabled) {
			t.Fatalf("its channel = %+v", c)
		}
	}
}

func TestTheDigestSaysWhatAgentsDidAndWhatWaitsForThePerson(t *testing.T) {
	w := newWorld(t)
	w.at(2026, 11, 24, 9, 0)
	w.settings(func(s *core.Settings) { s.Digest.Weekday = 0 }) // daily
	bot, _ := w.responder(15)
	helper := w.agent("helper", core.AgentKindAgent, core.ScopeRead)
	w.agent("reporter", core.AgentKindIntegration, core.ScopeIngest)
	w.low("wallet")
	w.empty("card")
	for _, inc := range w.open() {
		if inc.Title == "card" {
			_, err := w.e.HandOver(ctx, inc.ID, bot.Actor(core.ViaMCP), "the top-up needs your card")
			w.must(err)
		}
	}
	p := core.Proposal{Op: "update_meter", Input: json.RawMessage(`{}`), Agent: helper.Actor("").Ref(), Reason: "warn earlier"}
	w.must(w.e.Propose(ctx, &p, ApprovalData{Op: "update_meter", Title: "Change a meter", TitleZH: "修改额度", Subject: "wallet"}))

	// What the operations wrote to the log: the day's work, and older work
	// a daily digest has already told of.
	did := func(who NewAgent, typ string, ago time.Duration) {
		_, err := w.e.Record(ctx, core.Event{Type: typ, Actor: who.Actor(core.ViaMCP), At: w.now.Add(-ago)})
		w.must(err)
	}
	did(bot, core.EventIncidentAcknowledged, time.Hour)
	did(bot, core.EventIncidentAcknowledged, 3*time.Hour)
	did(bot, core.EventIncidentHandedOver, time.Minute)
	did(bot, core.EventIncidentAssigned, time.Hour) // taking it: a step, not an outcome
	did(bot, "meter.updated", 2*time.Hour)
	did(bot, core.EventIncidentNoted, 2*time.Hour)
	did(helper, core.EventProposalCreated, time.Minute)
	did(helper, core.EventIncidentAcknowledged, 30*time.Hour)

	w.dispatch() // the news itself
	w.must(w.e.SendDigest(ctx))
	got := w.dispatch()
	if len(got) != 1 {
		t.Fatalf("messages = %q", titles(got))
	}
	text := got[0].Text
	contains(t, text,
		"等你决定", "• helper 请你批准：修改额度 · wallet",
		"需要关注", "余额约", " · ops-bot 在处理",
		"智能体做了什么",
		"ops-bot 确认了 2 个问题，转交给你 1 个问题，做了 1 处改动，留言 1 条",
		"helper 请你批准 1 项改动")
	// Asks come before problems, and are not listed twice.
	if strings.Index(text, "等你决定") > strings.Index(text, "需要关注") || strings.Count(text, "请你批准：") != 1 {
		t.Errorf("digest = %s", text)
	}
	// The card was handed to the person: nobody else has it.
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "card") && strings.Contains(line, "在处理") {
			t.Errorf("a handed-over problem still reads as the agent's: %q", line)
		}
	}
	if strings.Contains(text, "reporter") {
		t.Errorf("an integration that did nothing was mentioned: %s", text)
	}

	// In English, and a week back.
	w.settings(func(s *core.Settings) { s.Language = "en"; s.Digest.Weekday = 2 })
	w.must(w.e.SendDigest(ctx))
	got = w.dispatch()
	contains(t, got[0].Text, "Asks you", "What agents did",
		"ops-bot acknowledged 2 problems, handed 1 problem to you, made 1 change, left 1 note",
		"helper acknowledged 1 problem, asked you for 1 change")
}

func TestTheDigestSaysWhenAgentsDidNothing(t *testing.T) {
	w := newWorld(t)
	w.must(w.e.SendDigest(ctx))
	if text := w.dispatch()[0].Text; strings.Contains(text, "智能体") {
		t.Errorf("without agents the digest spoke of them: %s", text)
	}
	w.agent("ops-bot", core.AgentKindAgent, core.ScopeRead)
	w.must(w.e.SendDigest(ctx))
	contains(t, w.dispatch()[0].Text, "智能体做了什么", "没有，智能体没有任何动作。")
}

func TestAnAgentTakingBackItsAcknowledgementTellsThePerson(t *testing.T) {
	setup := func() (*world, NewAgent, string) {
		w := newWorld(t)
		bot, botHook := w.responder(15)
		w.low("wallet")
		w.e.Dispatch(ctx)
		botHook.take()
		id := w.open()[0].ID
		_, err := w.e.Ack(ctx, id, true, bot.Actor(core.ViaMCP))
		w.must(err)
		return w, bot, id
	}

	// Taken back inside the hold: the person hears now — the agent had its
	// turn — and only once.
	w, bot, id := setup()
	w.advance(5 * time.Minute)
	expect(t, w.dispatch())
	_, err := w.e.Ack(ctx, id, false, bot.Actor(core.ViaMCP))
	w.must(err)
	expectStart(t, w.dispatch(), "余额约")
	w.advance(time.Hour)
	expect(t, w.dispatch())
	// Acknowledged and taken back again: they have been told already.
	_, err = w.e.Ack(ctx, id, true, bot.Actor(core.ViaMCP))
	w.must(err)
	_, err = w.e.Ack(ctx, id, false, bot.Actor(core.ViaMCP))
	w.must(err)
	expect(t, w.dispatch())

	// Taken back in quiet hours: it waits for the morning like any news.
	w, bot, id = setup()
	w.settings(func(s *core.Settings) {
		s.Quiet = core.QuietHours{Enabled: true, Start: "23:00", End: "08:00"}
	})
	w.at(2026, 11, 17, 2, 0)
	_, err = w.e.Ack(ctx, id, false, bot.Actor(core.ViaMCP))
	w.must(err)
	expect(t, w.dispatch())
	w.at(2026, 11, 17, 8, 0)
	expectStart(t, w.dispatch(), "余额约")

	// The person taking one back is not told what they are looking at.
	w, _, id = setup()
	_, err = w.e.Ack(ctx, id, false, core.Owner(core.ViaDashboard))
	w.must(err)
	w.advance(time.Hour)
	expect(t, w.dispatch())

	// Taking back what nobody acknowledged tells nobody anything.
	w, bot, id = setup()
	w.advance(time.Hour)
	expect(t, w.dispatch())
	_, err = w.e.Ack(ctx, id, false, bot.Actor(core.ViaMCP))
	w.must(err)
	expectStart(t, w.dispatch(), "余额约")
	_, err = w.e.Ack(ctx, id, false, bot.Actor(core.ViaMCP))
	w.must(err)
	expect(t, w.dispatch())
}
