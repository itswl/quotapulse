package ops

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
)

// Reference writes the catalog as Markdown: docs/operations.md is this, and a
// test keeps the two the same, so the reference cannot drift from the code.
func (o *Ops) Reference() string {
	var b strings.Builder
	b.WriteString(`# Operations

<!-- Generated from internal/ops by TestTheReferenceIsCurrent. Do not edit:
     run QUOTAPULSE_UPDATE_DOCS=1 go test ./internal/ops -run TestTheReferenceIsCurrent -->

Everything anyone can ask of QuotaPulse or do to it is one of these
operations. An agent calls them as MCP tools at ` + "`/mcp`" + `, over HTTP at
` + "`POST /api/v1/ops/{name}`" + ` with the input as the JSON body, or from a shell
with ` + "`quotapulse call {name} '{json}'`" + `. The dashboard's own routes carry out
the same operations under the same names. See [agents-and-the-person.md](agents-and-the-person.md) for how
they fit together.

- **Scope** is what the caller needs: ` + "`read`" + `, ` + "`act`" + `, ` + "`ingest`" + ` or
  ` + "`admin`" + `, which carries them all. An agent may hold a scope directly, or by
  proposal only: then calling a change it covers asks the person instead.
- **Changes** take ` + "`reason`" + `, written to the log, and — when they only touch
  QuotaPulse's own data — ` + "`dry_run`" + `, which rehearses them: they run for real,
  report what they would change, and are undone.
- **For** marks the few that belong to one side: deciding on a proposal is the
  person's; proposing is an agent's.
- **Never proposed** marks the few that hand out or bring in agents' keys: a
  proposal is read by every agent, so they need their scope held directly.

`)
	group := ""
	for _, op := range o.list {
		if op.Group != group {
			group = op.Group
			fmt.Fprintf(&b, "## %s\n\n", groupTitle(group))
		}
		fmt.Fprintf(&b, "### `%s`\n\n", op.Name)
		fmt.Fprintf(&b, "%s · %s\n\n", op.Title, op.TitleZH)
		b.WriteString(op.Summary + "\n\n")
		var facts []string
		facts = append(facts, "scope `"+op.Scope+"`")
		switch op.Effect {
		case Reads:
			facts = append(facts, "reads")
		case Changes:
			facts = append(facts, "changes")
		case Destroys:
			facts = append(facts, "**removes for good**")
		}
		if op.Idempotent {
			facts = append(facts, "idempotent")
		}
		if op.Rehearsable() {
			facts = append(facts, "rehearsable")
		}
		switch op.Audience {
		case PeopleOnly:
			facts = append(facts, "for the person")
		case AgentsOnly:
			facts = append(facts, "for agents")
		}
		if op.Keys {
			facts = append(facts, "never proposed")
		}
		if op.Event != "" {
			facts = append(facts, "logs `"+op.Event+"`")
		}
		b.WriteString(strings.Join(facts, " · ") + "\n\n")
		if rows := fields(op.InputSchema()); len(rows) > 0 {
			b.WriteString("| Input | Type | |\n| --- | --- | --- |\n")
			for _, row := range rows {
				b.WriteString(row + "\n")
			}
			b.WriteString("\n")
		}
	}
	return b.String()
}

func groupTitle(group string) string {
	switch group {
	case "work":
		return "Work: who you are, what is yours, what happened"
	case "incidents":
		return "Problems"
	}
	return strings.ToUpper(group[:1]) + group[1:]
}

// fields lists an input's fields as table rows: required ones first, then
// the rest, the common reason and dry_run last.
func fields(s *jsonschema.Schema) []string {
	if s == nil || len(s.Properties) == 0 {
		return nil
	}
	names := make([]string, 0, len(s.Properties))
	for name := range s.Properties {
		names = append(names, name)
	}
	rank := func(name string) int {
		switch {
		case slices.Contains(s.Required, name):
			return 0
		case name == fieldReason || name == fieldDryRun:
			return 2
		}
		return 1
	}
	sort.SliceStable(names, func(i, j int) bool {
		if a, b := rank(names[i]), rank(names[j]); a != b {
			return a < b
		}
		return names[i] < names[j]
	})
	rows := make([]string, 0, len(names))
	for _, name := range names {
		prop := s.Properties[name]
		label := "`" + name + "`"
		if slices.Contains(s.Required, name) {
			label += " *(required)*"
		}
		about := strings.ReplaceAll(prop.Description, "|", "\\|")
		rows = append(rows, fmt.Sprintf("| %s | %s | %s |", label, typeOf(prop), about))
	}
	return rows
}

func typeOf(s *jsonschema.Schema) string {
	t := s.Type
	if t == "" && len(s.Types) > 0 {
		var kept []string
		for _, each := range s.Types {
			if each != "null" {
				kept = append(kept, each)
			}
		}
		t = strings.Join(kept, " or ")
	}
	if t == "array" && s.Items != nil {
		return "list of " + typeOf(s.Items)
	}
	if t == "" {
		return "any"
	}
	return t
}
