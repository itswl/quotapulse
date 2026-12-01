package demo

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/itswl/quotapulse/internal/core"
	"github.com/itswl/quotapulse/internal/ops"
)

// The agents' part of the story. Everything here goes through the
// operations, as the person at the dashboard and the agents themselves
// would: the log reads as it would in life, and every screen that shows
// agents has something real to show.
//
// Three agents: an ops agent that answers first and may only propose
// changes to settings and rules; a coding agent that checks headroom before
// long runs; and a script that reports what Claude Code costs.

type cast struct {
	ops, coding ops.Principal
}

func (w *World) call(ctx context.Context, o *ops.Ops, p ops.Principal, op string, input map[string]any, into any) error {
	raw, _ := json.Marshal(input)
	res, err := o.Do(ctx, p, op, raw, ops.Options{Lang: w.lang})
	if err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	if into != nil {
		out, _ := json.Marshal(res.Output)
		return json.Unmarshal(out, into)
	}
	return nil
}

// agentsArrive is the person setting the agents up, three days ago: who they
// are, what each may do, how the ops agent is woken, and that it answers
// first.
func (w *World) agentsArrive(ctx context.Context, o *ops.Ops) error {
	person := ops.Person(core.ViaDashboard)
	defer w.ago(0)
	type added struct {
		Agent struct{ ID string }
		Key   string
	}
	var opsAgent added
	w.ago(74 * time.Hour)
	if err := w.call(ctx, o, person, "add_agent", map[string]any{
		"name": w.pick("ops-agent", "运维助手"),
		"description": w.pick("Watches the balances and handles the routine. Asks before it changes a rule or a setting.",
			"盯着余额，处理日常的事；改规则、改设置之前先问。"),
		"scopes": []string{core.ScopeRead, core.ScopeAct}, "propose": []string{core.ScopeAdmin},
	}, &opsAgent); err != nil {
		return err
	}
	w.ago(73*time.Hour + 50*time.Minute)
	var coding, reporter added
	if err := w.call(ctx, o, person, "add_agent", map[string]any{
		"name":        w.pick("coding-agent", "编程助手"),
		"description": w.pick("Checks headroom before a long run, and keeps the plans' renewal dates.", "长任务开跑前查余量，顺便记着各个套餐的续费日。"),
		"scopes":      []string{core.ScopeRead, core.ScopeAct},
	}, &coding); err != nil {
		return err
	}
	w.ago(73*time.Hour + 45*time.Minute)
	if err := w.call(ctx, o, person, "add_agent", map[string]any{
		"name": "claude-code-reporter", "kind": core.AgentKindIntegration,
		"description": w.pick("Reports what Claude Code has cost this month, every ten minutes.", "每十分钟上报一次 Claude Code 本月的花费。"),
		"scopes":      []string{core.ScopeIngest},
	}, &reporter); err != nil {
		return err
	}
	w.ago(73*time.Hour + 30*time.Minute)
	if err := w.call(ctx, o, person, "add_channel", map[string]any{
		"name": w.pick("ops-agent wake-up", "运维助手 · 唤醒"), "type": "webhook",
		"config": map[string]string{"url": "https://agent.example/quotapulse/wake"},
		"topics": []string{core.TopicMeters, core.TopicSystem}, "agent": opsAgent.Agent.ID,
	}, nil); err != nil {
		return err
	}
	// Each has been in touch since; the reporter reports every few minutes.
	w.ago(0)
	for _, key := range []string{opsAgent.Key, coding.Key, reporter.Key} {
		o.Engine().Authenticate(ctx, key)
	}
	// Answering first is set now, before the incidents below open: a
	// setting changed in the past would judge the meters against a clock
	// their readings are not on.
	return w.call(ctx, o, person, "update_settings", map[string]any{
		"responder": opsAgent.Agent.ID, "hold_minutes": 15,
		"reason": w.pick("Let the ops agent take the routine first.", "日常的事先交给运维助手。"),
	}, nil)
}

// agentsAtWork is the morning after: the incidents that opened went to the
// ops agent first. It hands the one it cannot fix to the person, deals
// with one itself, and asks the person to change a rule that only makes
// noise. The coding agent leaves a note on its way to a long run.
func (w *World) agentsAtWork(ctx context.Context, o *ops.Ops) error {
	e := o.Engine()
	agents, err := e.Agents(ctx)
	if err != nil {
		return err
	}
	var team cast
	for _, a := range agents {
		switch a.Name {
		case w.pick("ops-agent", "运维助手"):
			team.ops = ops.AgentPrincipal(a, core.ViaMCP)
		case w.pick("coding-agent", "编程助手"):
			team.coding = ops.AgentPrincipal(a, core.ViaMCP)
		}
	}
	if team.ops.Agent == nil || team.coding.Agent == nil {
		return fmt.Errorf("the agents are not there")
	}
	open, err := e.Store().OpenIncidents(ctx)
	if err != nil {
		return err
	}
	meters, err := e.Meters(ctx, w.lang)
	if err != nil {
		return err
	}
	provider := map[string]string{} // meter id → provider
	for _, m := range meters {
		if m.Account != nil {
			provider[m.ID] = m.Account.Provider
		}
	}

	for _, inc := range open {
		switch {
		case inc.Kind == core.IncidentFailing:
			// A key that no longer works: only the person can make a new one.
			if err := w.call(ctx, o, team.ops, "note_incident", map[string]any{"incident": inc.ID,
				"text": w.pick("The platform answers 401: the key on file was revoked, not mistyped. Retried twice.",
					"平台回 401：存着的密钥被吊销了，不是填错。已重试两次。")}, nil); err != nil {
				return err
			}
			if err := w.call(ctx, o, team.ops, "hand_over", map[string]any{"incident": inc.ID,
				"note": w.pick("Needs a new key from the Kimi console — I cannot create one. Paste it under Accounts and I will check it reads.",
					"需要去 Kimi 控制台新建一个密钥，这个我做不了。贴到「账户」里，我来确认能读到。")}, nil); err != nil {
				return err
			}
		case inc.Kind == core.IncidentLevel && provider[inc.SubjectID] == "openrouter":
			// A balance running down for a known reason: handled, nobody woken.
			if err := w.call(ctx, o, team.coding, "note_incident", map[string]any{"incident": inc.ID,
				"text": w.pick("Checked before a two-hour run: enough for it, about four days at this pace.",
					"两小时的任务开跑前查过：够用，按现在的速度还能撑四天左右。")}, nil); err != nil {
				return err
			}
			if err := w.call(ctx, o, team.ops, "acknowledge", map[string]any{"incident": inc.ID,
				"reason": w.pick("The spend is last night's batch, which is done; the card tops it up on the 1st.",
					"消耗来自昨晚的批处理，已经跑完；每月 1 号会自动充值。")}, nil); err != nil {
				return err
			}
		}
	}
	// A threshold that wakes the person every week for a balance that is
	// always topped up in time: the agent may not change it, so it asks.
	for _, m := range meters {
		if m.Account == nil || m.Account.Provider != "siliconflow" {
			continue
		}
		if err := w.call(ctx, o, team.ops, "update_meter", map[string]any{"meter": m.ID,
			"rules": map[string]any{"low": 5},
			"reason": w.pick("This balance sits between 6 and 8 and is topped up every month; a threshold of 10 wakes you every week for nothing.",
				"这个余额一直在 6 到 8 之间，每月都会充值；提醒线设在 10，每周都白白提醒你一次。"),
		}, nil); err != nil {
			return err
		}
	}
	return nil
}
