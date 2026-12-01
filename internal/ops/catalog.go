package ops

import (
	"reflect"

	"github.com/itswl/quotapulse/internal/core"
)

// The catalog. Each entry is everything a door needs to offer an operation;
// its handler lives in the file named for its subject.
//
// Descriptions are written for an agent choosing a tool: what it does, when
// to use it, and what it does not do.

// Log entry types written by the changes below, beyond those in core.
const (
	eventMeterUpdated    = "meter.updated"
	eventMeterMuted      = "meter.muted"
	eventMeterUnmuted    = "meter.unmuted"
	eventMeterDeleted    = "meter.deleted"
	eventDateAdded       = "date.added"
	eventDateUpdated     = "date.updated"
	eventDateCompleted   = "date.completed"
	eventDateReopened    = "date.reopened"
	eventDateSnoozed     = "date.snoozed"
	eventDateUnsnoozed   = "date.unsnoozed"
	eventDateDeleted     = "date.deleted"
	eventAccountAdded    = "account.added"
	eventAccountUpdated  = "account.updated"
	eventAccountDeleted  = "account.deleted"
	eventChannelAdded    = "channel.added"
	eventChannelUpdated  = "channel.updated"
	eventChannelDeleted  = "channel.deleted"
	eventChannelTested   = "channel.tested"
	eventDeliveryRetried = "delivery.retried"
	eventDigestSent      = "digest.sent"
	eventAgentAdded      = "agent.added"
	eventAgentUpdated    = "agent.updated"
	eventAgentKeyRotated = "agent.key_rotated"
	eventAgentRemoved    = "agent.removed"
	eventSettingsUpdated = "settings.updated"
	eventProviderSaved   = "provider.saved"
	eventProviderDeleted = "provider.deleted"
	eventBackedUp        = "system.backed_up"
	eventImported        = "system.imported"
)

func newValue(t reflect.Type) any { return reflect.New(t).Interface() }

func (o *Ops) define() {
	read, act, ingest, admin := core.ScopeRead, core.ScopeAct, core.ScopeIngest, core.ScopeAdmin

	// ---------- work: who you are, what is yours, what happened ----------

	define(o, Op{Name: "whoami", Group: "work", Scope: read, Effect: Reads, Idempotent: true,
		Title: "Who am I", TitleZH: "我是谁",
		Summary: "Who you are to QuotaPulse: your grants — what you may do directly and what only by proposal — whether you answer first for new incidents, how much work is yours, and the person's language. Call it once when you start."},
		o.whoami)
	define(o, Op{Name: "inbox", Group: "work", Scope: read, Effect: Reads, Idempotent: true,
		Title: "What is mine", TitleZH: "我的待办",
		Summary: "What is yours to handle: open incidents assigned to you, and — for an agent — what became of your proposals; for the person, the changes agents asked them to decide. As the first responder, also the incidents nobody owns yet. Says what to do next."},
		o.inbox)
	define(o, Op{Name: "changes", Group: "work", Scope: read, Effect: Reads,
		Title: "What happened since", TitleZH: "新发生的事",
		Summary: "What happened since you last asked, oldest first: incidents opening, escalating and resolving, who took or handed over what, notes, changes to dates and settings, proposals and decisions. Without after it reads on from where your last call left off. With wait it sleeps until something happens, up to 50 seconds — the way to wait for work without polling."},
		o.changes)
	define(o, Op{Name: "list_activity", Group: "work", Scope: read, Effect: Reads, Idempotent: true,
		Title: "The log", TitleZH: "动态记录",
		Summary: "The log, newest first: everything that happened and who did it — the person, an agent or QuotaPulse itself — with what they said and what they changed. Filter by who, by type, by incident or by what it was about, and page back with before."},
		o.listActivity)

	// ---------- incidents ----------

	define(o, Op{Name: "attention", Group: "incidents", Scope: read, Effect: Reads, Idempotent: true,
		Title: "What needs attention", TitleZH: "需要关注的事",
		Summary: "What is open right now and what is coming up. Returns the overall status, every open incident with a plain-language headline and who owns it, the dates inside the look-ahead window, and whether notifications are muted."},
		o.attention)
	define(o, Op{Name: "list_incidents", Group: "incidents", Scope: read, Effect: Reads, Idempotent: true,
		Title: "Incident history", TitleZH: "事件历史",
		Summary: "Past and present incidents, newest first: what happened, when it opened and was resolved, and who owns it. Filter by state or by the thing it is about, and page back through a long history."},
		o.listIncidents)
	define(o, Op{Name: "get_incident", Group: "incidents", Scope: read, Effect: Reads, Idempotent: true,
		Title: "One incident in full", TitleZH: "事件详情",
		Summary: "One incident: its headline and facts, who owns it, its timeline — who took it, what was noted, what was sent and to whom — the meter or date it is about, the proposal on an approval, and the operations you can use on it now."},
		o.getIncident)
	define(o, Op{Name: "acknowledge", Group: "incidents", Scope: act, Effect: Changes, Idempotent: true, Atomic: true,
		Event: core.EventIncidentAcknowledged, Title: "Acknowledge an incident", TitleZH: "确认事件",
		Summary: "Acknowledge an open incident: it stays open until its cause is gone, but stops repeating its notification, and a message still held back for the first responder is dropped. Say in reason what was done; acknowledge only what is handled or being handled, never to tidy the list."},
		o.acknowledge)
	define(o, Op{Name: "unacknowledge", Group: "incidents", Scope: act, Effect: Changes, Idempotent: true, Atomic: true,
		Event: core.EventIncidentUnacknowledged, Title: "Take back an acknowledgement", TitleZH: "撤回确认",
		Summary: "Take back an acknowledgement: the incident repeats its notification again."},
		o.unacknowledge)
	define(o, Op{Name: "take_incident", Group: "incidents", Scope: act, Effect: Changes, Idempotent: true, Atomic: true,
		Event: core.EventIncidentAssigned, Title: "Take an incident", TitleZH: "接手事件",
		Summary: "Make an open incident yours, so the person and other agents see who is on it. An integration cannot own one."},
		o.takeIncident)
	define(o, Op{Name: "assign_incident", Group: "incidents", Scope: act, Effect: Changes, Idempotent: true, Atomic: true,
		Event: core.EventIncidentAssigned, Title: "Give an incident to someone", TitleZH: "分派事件",
		Summary: "Give an open incident to the person, to an agent by name, or to nobody. An agent given one is told on its own channels, with the reason. To hand work to the person because you cannot finish it, use hand_over instead: it tells them."},
		o.assignIncident)
	define(o, Op{Name: "hand_over", Group: "incidents", Scope: act, Effect: Changes, Atomic: true, Audience: AgentsOnly,
		Event: core.EventIncidentHandedOver, Title: "Hand an incident to the person", TitleZH: "转交给用户",
		Summary: "Hand an open incident to the person when you cannot or should not finish it alone, with a note saying what you found, what you tried and what they must do. They are told now, through their channels, note first — what was held back for you is dropped."},
		o.handOver)
	define(o, Op{Name: "note_incident", Group: "incidents", Scope: act, Effect: Changes, Atomic: true,
		Event: core.EventIncidentNoted, Title: "Leave a note on an incident", TitleZH: "给事件留言",
		Summary: "Add a note to an incident's timeline: what you found, what you did, what you are waiting for. It is how the person and other agents learn what happened without asking."},
		o.noteIncident)

	// ---------- meters ----------

	define(o, Op{Name: "list_meters", Group: "meters", Scope: read, Effect: Reads, Idempotent: true,
		Title: "Meters and headroom", TitleZH: "额度与余量",
		Summary: "Every balance, quota and spend counter with its current value, forecast and a one-word headroom verdict (ok, low, exhausted, unknown). Use it before a large job to pick an account that can take it."},
		o.listMeters)
	define(o, Op{Name: "get_meter", Group: "meters", Scope: read, Effect: Reads, Idempotent: true,
		Title: "One meter in detail", TitleZH: "额度详情",
		Summary: "A meter's forecast, rules, open incidents, recent daily spend and top-ups. Identify it by id, or by name as shown in list_meters."},
		o.getMeter)
	define(o, Op{Name: "mute_meter", Group: "meters", Scope: act, Effect: Changes, Idempotent: true, Atomic: true,
		Event: eventMeterMuted, Title: "Mute a meter", TitleZH: "静音额度",
		Summary: "Hold back notifications about a meter until a moment. Its incidents keep opening and resolving."},
		o.muteMeter)
	define(o, Op{Name: "unmute_meter", Group: "meters", Scope: act, Effect: Changes, Idempotent: true, Atomic: true,
		Event: eventMeterUnmuted, Title: "Unmute a meter", TitleZH: "取消静音",
		Summary: "Stop holding back a meter's notifications."},
		o.unmuteMeter)
	define(o, Op{Name: "update_meter", Group: "meters", Scope: admin, Effect: Changes, Atomic: true,
		Event: eventMeterUpdated, Title: "Change a meter", TitleZH: "修改额度",
		Summary: "Change a meter's name, whether it is hidden, its sort order, its unit (for a meter reported from outside) or its rules, and answer with the meter as get_meter shows it. A field left out keeps its value; rules, when sent, replace the old ones as a whole. Rehearse with dry_run to see which incidents new rules would open."},
		o.updateMeter)
	define(o, Op{Name: "delete_meter", Group: "meters", Scope: admin, Effect: Destroys, Atomic: true,
		Event: eventMeterDeleted, Title: "Delete a meter", TitleZH: "删除额度",
		Summary: "Delete a meter and its history for good. Only a meter reported from outside, or one its provider has stopped reporting, can be deleted; hide the others with update_meter."},
		o.deleteMeter)
	define(o, Op{Name: "record_reading", Group: "meters", Scope: ingest, Effect: Changes, Idempotent: true, Atomic: true,
		Title: "Report a reading", TitleZH: "上报读数",
		Summary: "Report the current value of something QuotaPulse cannot read itself: what a local tool has cost so far (kind counter), a balance or a quota. The first reading for a new meter must say its kind."},
		o.recordReading)
	define(o, Op{Name: "record_readings", Group: "meters", Scope: ingest, Effect: Changes, Idempotent: true, Atomic: true,
		Title: "Report several readings", TitleZH: "批量上报读数",
		Summary: "Report up to 500 readings at once, each in the shape record_reading takes."},
		o.recordReadings)

	// ---------- dates ----------

	define(o, Op{Name: "list_dates", Group: "dates", Scope: read, Effect: Reads, Idempotent: true,
		Title: "Upcoming dates", TitleZH: "近期日期",
		Summary: "Renewals, birthdays, anniversaries and expiries, soonest first, with how many days are left and when they remind. Lunar dates are already converted."},
		o.listDates)
	define(o, Op{Name: "preview_date", Group: "dates", Scope: read, Effect: Reads, Idempotent: true,
		Title: "Where a rule lands", TitleZH: "预览日期规则",
		Summary: "Show where a date's rule would land, without saving anything: the next occurrence, the three after it and, for a lunar rule, the lunar date. Takes the same rule fields as add_date. Use it to check a rule before adding it."},
		o.previewDate)
	define(o, Op{Name: "add_date", Group: "dates", Scope: act, Effect: Changes, Atomic: true,
		Event: eventDateAdded, Title: "Add a date", TitleZH: "添加日期",
		Summary: "Add a reminder for a renewal, birthday, anniversary, holiday, expiry or anything else with a date. Supports weekly, monthly, yearly and one-off dates, and the lunar calendar for monthly and yearly ones. Search list_dates first: a date with the same title and rule is refused as a duplicate."},
		o.addDate)
	define(o, Op{Name: "update_date", Group: "dates", Scope: act, Effect: Changes, Atomic: true,
		Event: eventDateUpdated, Title: "Change a date", TitleZH: "修改日期",
		Summary: "Change a date's title, kind, rule, reminder days, amount, group, notes or whether it is enabled. Send only what should change; everything else is left as it is."},
		o.updateDate)
	define(o, Op{Name: "complete_date", Group: "dates", Scope: act, Effect: Changes, Idempotent: true, Atomic: true,
		Event: eventDateCompleted, Title: "Mark a date as done", TitleZH: "标记日期已办",
		Summary: "Mark the upcoming occurrence of a date as dealt with — paid, renewed, celebrated. Its reminders stop and it moves on to the next occurrence. Only for an occurrence that has actually been dealt with."},
		o.completeDate)
	define(o, Op{Name: "reopen_date", Group: "dates", Scope: act, Effect: Changes, Idempotent: true, Atomic: true,
		Event: eventDateReopened, Title: "Take back a done mark", TitleZH: "撤回已办",
		Summary: "Take back the last \"done\" mark on a date, so the occurrence it covered is upcoming again."},
		o.reopenDate)
	define(o, Op{Name: "snooze_date", Group: "dates", Scope: act, Effect: Changes, Idempotent: true, Atomic: true,
		Event: eventDateSnoozed, Title: "Hold back a date's reminders", TitleZH: "暂缓日期提醒",
		Summary: "Hold back a date's reminders until after a day. The date still shows as upcoming."},
		o.snoozeDate)
	define(o, Op{Name: "unsnooze_date", Group: "dates", Scope: act, Effect: Changes, Idempotent: true, Atomic: true,
		Event: eventDateUnsnoozed, Title: "Wake a date up", TitleZH: "恢复日期提醒",
		Summary: "Stop holding back a date's reminders."},
		o.unsnoozeDate)
	define(o, Op{Name: "delete_date", Group: "dates", Scope: act, Effect: Destroys, Atomic: true,
		Event: eventDateDeleted, Title: "Delete a date", TitleZH: "删除日期",
		Summary: "Delete a date and its reminders for good. To silence it for a while, snooze it; to switch it off without losing it, disable it with update_date."},
		o.deleteDate)

	// ---------- spend ----------

	define(o, Op{Name: "get_spend", Group: "spend", Scope: read, Effect: Reads, Idempotent: true,
		Title: "Spend for a month", TitleZH: "月度花费",
		Summary: "What the meters burned in a calendar month, converted to the base currency where a rate is known, day by day, with the month-end projection, the renewals that fall in the month and the totals of the months before."},
		o.getSpend)

	// ---------- accounts ----------

	define(o, Op{Name: "list_accounts", Group: "accounts", Scope: read, Effect: Reads, Idempotent: true,
		Title: "Accounts", TitleZH: "账户",
		Summary: "The accounts that are read from their platforms: which provider, how often, whether the last read succeeded and why not, and the credential as the dashboard shows it, secrets masked."},
		o.listAccounts)
	define(o, Op{Name: "sample_now", Group: "accounts", Scope: act, Effect: Changes, Idempotent: true, Atomic: true,
		Title: "Read accounts now", TitleZH: "立即读取",
		Summary: "Ask for a fresh reading of one account, or of all of them, instead of waiting for the schedule. The reading arrives within seconds; call list_meters again to see it."},
		o.sampleNow)
	define(o, Op{Name: "test_account", Group: "accounts", Scope: admin, Effect: Reads,
		Title: "Try a credential", TitleZH: "测试凭据",
		Summary: "Try a credential against a platform without saving anything, and report what came back: whether it worked, the status, the latency, the meters it found and the raw response."},
		o.testAccount)
	define(o, Op{Name: "add_account", Group: "accounts", Scope: admin, Effect: Changes, Atomic: true,
		Event: eventAccountAdded, Title: "Add an account", TitleZH: "添加账户",
		Summary: "Add an account whose balances and quotas are read from a platform. Its credential is the platform's key: it is stored encrypted and shown masked from then on. Try it first with test_account."},
		o.addAccount)
	define(o, Op{Name: "update_account", Group: "accounts", Scope: admin, Effect: Changes, Atomic: true,
		Event: eventAccountUpdated, Title: "Change an account", TitleZH: "修改账户",
		Summary: "Change an account's name, credential, group, how often it is read, or whether it is enabled. A field left out keeps its value; a secret left out keeps its stored value."},
		o.updateAccount)
	define(o, Op{Name: "delete_account", Group: "accounts", Scope: admin, Effect: Destroys, Atomic: true,
		Event: eventAccountDeleted, Title: "Delete an account", TitleZH: "删除账户",
		Summary: "Delete an account together with its meters and their history. To stop reading it for a while, disable it with update_account."},
		o.deleteAccount)

	// ---------- notifications ----------

	define(o, Op{Name: "list_deliveries", Group: "notifications", Scope: read, Effect: Reads, Idempotent: true,
		Title: "Notification log", TitleZH: "通知记录",
		Summary: "The messages QuotaPulse sent, or tried to send, newest first: which incident, which channel, whether it went, and the error when it did not. This is where to look when someone was not notified."},
		o.listDeliveries)
	define(o, Op{Name: "list_channel_types", Group: "notifications", Scope: read, Effect: Reads, Idempotent: true,
		Title: "Kinds of notification channel", TitleZH: "通知渠道类型",
		Summary: "Every kind of channel that can be created, with the settings each one needs."},
		o.listChannelTypes)
	define(o, Op{Name: "list_channels", Group: "notifications", Scope: admin, Effect: Reads, Idempotent: true,
		Title: "Notification channels", TitleZH: "通知渠道",
		Summary: "The channels notifications go through, with their settings — secrets masked — how their recent deliveries went, and, for a channel that wakes an agent, which one."},
		o.listChannels)
	define(o, Op{Name: "add_channel", Group: "notifications", Scope: admin, Effect: Changes, Atomic: true,
		Event: eventChannelAdded, Title: "Add a notification channel", TitleZH: "添加通知渠道",
		Summary: "Add a channel notifications go through. A new channel hears about everything unless told otherwise. Give agent to make it an agent's: how that agent is woken — it hears at once, through quiet hours, and is told when an incident is assigned to it."},
		o.addChannel)
	define(o, Op{Name: "update_channel", Group: "notifications", Scope: admin, Effect: Changes, Atomic: true,
		Event: eventChannelUpdated, Title: "Change a notification channel", TitleZH: "修改通知渠道",
		Summary: "Change a channel's name, settings, what it hears about, the least severity it wants, whether it is enabled, or which agent it wakes. A field left out keeps its value; a secret left out keeps its stored value."},
		o.updateChannel)
	define(o, Op{Name: "delete_channel", Group: "notifications", Scope: admin, Effect: Destroys, Atomic: true,
		Event: eventChannelDeleted, Title: "Delete a notification channel", TitleZH: "删除通知渠道",
		Summary: "Delete a notification channel for good. To silence it for a while, disable it with update_channel."},
		o.deleteChannel)
	define(o, Op{Name: "test_channel", Group: "notifications", Scope: admin, Effect: Changes, Idempotent: true,
		Event: eventChannelTested, Title: "Send a test message", TitleZH: "发送测试消息",
		Summary: "Send a test message through a channel now. A refusal by the platform comes back as the answer rather than as a failure."},
		o.testChannel)
	define(o, Op{Name: "send_digest", Group: "notifications", Scope: admin, Effect: Changes, Idempotent: true,
		Event: eventDigestSent, Title: "Send the digest now", TitleZH: "立即发送摘要",
		Summary: "Send the digest — the periodic summary — now, in the background, instead of waiting for its schedule."},
		o.sendDigest)
	define(o, Op{Name: "retry_delivery", Group: "notifications", Scope: admin, Effect: Changes, Idempotent: true, Atomic: true,
		Event: eventDeliveryRetried, Title: "Send a message again", TitleZH: "重发消息",
		Summary: "Queue a failed delivery again, from the notification log."},
		o.retryDelivery)

	// ---------- agents ----------

	define(o, Op{Name: "list_agents", Group: "agents", Scope: read, Effect: Reads, Idempotent: true,
		Title: "Agents", TitleZH: "智能体",
		Summary: "Every agent and integration: what each is for, what it may do directly and by proposal, whether it answers first, how much open work it owns and when it was last seen. Never their keys. Use it to find an agent to give an incident to."},
		o.listAgents)
	define(o, Op{Name: "add_agent", Keys: true, Group: "agents", Scope: admin, Effect: Changes, Atomic: true,
		Event: eventAgentAdded, Title: "Add an agent", TitleZH: "添加智能体",
		Summary: "Add an agent or an integration with a key of its own and its grants: scopes it uses directly, and scopes it may only propose under. The answer carries the key this one time, with an MCP configuration to connect with: hand it on, and never store it anywhere else."},
		o.addAgent)
	define(o, Op{Name: "update_agent", Group: "agents", Scope: admin, Effect: Changes, Atomic: true,
		Event: eventAgentUpdated, Title: "Change an agent", TitleZH: "修改智能体",
		Summary: "Change an agent's name, kind, description, grants, key expiry, or whether it is enabled. Scopes and propose, when sent, replace the old lists. A disabled agent keeps its history; its key is refused."},
		o.updateAgent)
	define(o, Op{Name: "rotate_agent_key", Keys: true, Group: "agents", Scope: admin, Effect: Changes, Atomic: true,
		Event: eventAgentKeyRotated, Title: "Give an agent a new key", TitleZH: "更换智能体密钥",
		Summary: "Give an agent a new key; the old one stops working at once. The answer carries the new key this one time."},
		o.rotateAgentKey)
	define(o, Op{Name: "remove_agent", Group: "agents", Scope: admin, Effect: Destroys, Atomic: true,
		Event: eventAgentRemoved, Title: "Remove an agent", TitleZH: "移除智能体",
		Summary: "Remove an agent and its key for good. Its open incidents go back to nobody, it stops answering first, and the channels that woke it are switched off. What it did stays in the log. To stop it for a while, disable it with update_agent."},
		o.removeAgent)

	// ---------- proposals ----------

	define(o, Op{Name: "list_proposals", Group: "proposals", Scope: read, Effect: Reads, Idempotent: true,
		Title: "Proposals", TitleZH: "变更请求",
		Summary: "Changes agents asked the person to decide: what each would do, rehearsed when it was asked, and how it ended. Pending ones by default."},
		o.listProposals)
	define(o, Op{Name: "get_proposal", Group: "proposals", Scope: read, Effect: Reads, Idempotent: true,
		Title: "One proposal", TitleZH: "变更请求详情",
		Summary: "One proposal: the operation and its input, secrets masked, what it would do, and — once decided — who decided, what they said, and what the change answered or why it failed."},
		o.getProposal)
	define(o, Op{Name: "propose", Group: "proposals", Scope: read, Effect: Changes, Audience: AgentsOnly,
		Title: "Propose a change", TitleZH: "提出变更",
		Summary: "Ask the person to approve a change instead of making it: name an operation you may call, directly or by proposal, and its input. It is checked and rehearsed now, so they see exactly what it would do, and it waits for them in the dashboard and in their notifications. A call you may only propose becomes a proposal by itself; use this when you could make the change but think the person should decide."},
		o.proposeOp)
	define(o, Op{Name: "withdraw_proposal", Group: "proposals", Scope: read, Effect: Changes, Atomic: true, Audience: AgentsOnly,
		Title: "Withdraw a proposal", TitleZH: "撤回变更请求",
		Summary: "Withdraw one of your own proposals that the person has not decided yet: it is no longer needed, or you found another way."},
		o.withdrawProposal)
	define(o, Op{Name: "approve_proposal", Group: "proposals", Scope: admin, Effect: Changes, Audience: PeopleOnly,
		Title: "Approve a proposal", TitleZH: "批准变更请求",
		Summary: "Approve an agent's proposal: the change is made now, as the agent's, approved by you. If it can no longer be made, the proposal ends as failed, with why."},
		o.approveProposal)
	define(o, Op{Name: "reject_proposal", Group: "proposals", Scope: admin, Effect: Changes, Atomic: true, Audience: PeopleOnly,
		Title: "Reject a proposal", TitleZH: "驳回变更请求",
		Summary: "Reject an agent's proposal, with a note for the agent saying why or what to do instead."},
		o.rejectProposal)

	// ---------- settings ----------

	define(o, Op{Name: "get_settings", Group: "settings", Scope: read, Effect: Reads, Idempotent: true,
		Title: "Settings", TitleZH: "设置",
		Summary: "The person's settings: time zone, language, base currency and exchange rates, how often accounts are read, reminder time, quiet hours, the digest, retention, the first responder and more."},
		o.getSettings)
	define(o, Op{Name: "update_settings", Group: "settings", Scope: admin, Effect: Changes, Idempotent: true, Atomic: true,
		Event: eventSettingsUpdated, Title: "Change settings", TitleZH: "修改设置",
		Summary: "Change the person's settings. Send only what should change: time zone, language, base currency, exchange rates, how often accounts are read, defaults for warnings, reminder time, quiet hours, the digest, retention, how far ahead dates are listed, the dashboard's public address, or the first responder and its hold."},
		o.updateSettings)
	define(o, Op{Name: "list_providers", Group: "settings", Scope: read, Effect: Reads, Idempotent: true,
		Title: "Providers", TitleZH: "平台",
		Summary: "Every provider an account can be read through: the built-in catalog and the person's own definitions, with the credential fields each one needs."},
		o.listProviders)
	define(o, Op{Name: "save_provider", Group: "settings", Scope: admin, Effect: Changes, Idempotent: true, Atomic: true,
		Event: eventProviderSaved, Title: "Save a provider definition", TitleZH: "保存平台定义",
		Summary: "Save a provider definition of the person's own — how to call a platform and how to read the meters out of its answer. A built-in provider cannot be replaced; save a changed copy under another id."},
		o.saveProvider)
	define(o, Op{Name: "delete_provider", Group: "settings", Scope: admin, Effect: Destroys, Atomic: true,
		Event: eventProviderDeleted, Title: "Delete a provider definition", TitleZH: "删除平台定义",
		Summary: "Delete a provider definition of the person's own. Built-in providers cannot be deleted, and one that an account still uses is refused."},
		o.deleteProvider)

	// ---------- system ----------

	define(o, Op{Name: "get_system", Group: "system", Scope: admin, Effect: Reads, Idempotent: true,
		Title: "System state", TitleZH: "系统状态",
		Summary: "The version, whether notifications are muted, how much is stored, and what each background loop last did."},
		o.getSystem)
	define(o, Op{Name: "backup_now", Group: "system", Scope: admin, Effect: Changes,
		Event: eventBackedUp, Title: "Back the database up now", TitleZH: "立即备份",
		Summary: "Write a backup of the database now, instead of waiting for the schedule."},
		o.backupNow)
	define(o, Op{Name: "export_bundle", Group: "system", Scope: admin, Effect: Reads, Idempotent: true,
		Title: "Export everything as a bundle", TitleZH: "导出配置包",
		Summary: "Export the configuration — settings, providers, channels, accounts, meters, dates, agents — as a bundle, the same file the dashboard's export gives. With secrets it carries credentials in the clear and agents' key hashes; with history it carries the readings too."},
		o.exportBundle)
	define(o, Op{Name: "import_bundle", Keys: true, Group: "system", Scope: admin, Effect: Changes, Atomic: true,
		Event: eventImported, Title: "Import a bundle", TitleZH: "导入配置包",
		Summary: "Merge a bundle — an export file's contents — into this instance, all of it or none. Nothing that already exists under the same name is overwritten: it is skipped and reported."},
		o.importBundle)
}
