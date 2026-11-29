package mcp_test

import (
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/extensions/skills"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/itswl/quotapulse/internal/core"
	"github.com/itswl/quotapulse/internal/engine"
)

// connectSkillClient connects a client that, like the ones that load
// skills, knows the Skills extension's methods.
func (w *world) connectSkillClient(scopes ...string) *sdk.ClientSession {
	w.t.Helper()
	token, err := w.engine.CreateToken(ctx, engine.TokenInput{Name: "skill-agent", Scopes: scopes})
	if err != nil {
		w.t.Fatal(err)
	}
	client := sdk.NewClient(&sdk.Implementation{Name: "skill-agent", Version: "1"}, nil)
	if err := skills.AddMethods(client); err != nil {
		w.t.Fatal(err)
	}
	session, err := client.Connect(ctx, &sdk.StreamableClientTransport{
		Endpoint: w.url, HTTPClient: &http.Client{Transport: bearer{token.Secret}}, DisableStandaloneSSE: true, MaxRetries: -1,
	}, nil)
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { session.Close() })
	return session
}

// theSkill is what a client that speaks the extension is offered: exactly
// one skill, listed and got.
func theSkill(t *testing.T, session *sdk.ClientSession) *skills.Skill {
	t.Helper()
	var listed []*skills.Skill
	for skill, err := range skills.List(ctx, session, nil, nil) {
		if err != nil {
			t.Fatal(err)
		}
		listed = append(listed, skill)
	}
	if len(listed) != 1 || listed[0].URI != "skill://quotapulse/SKILL.md" {
		var uris []string
		for _, s := range listed {
			uris = append(uris, s.URI)
		}
		t.Fatalf("skills listed: %v", uris)
	}
	got, err := skills.Get(ctx, session, &skills.GetSkillParams{URI: listed[0].URI})
	if err != nil {
		t.Fatal(err)
	}
	return got.Skill
}

func TestASkillClientIsOfferedTheQuotaPulseSkillWithAManifestItCanVerify(t *testing.T) {
	w := newWorld(t)
	session := w.connectSkillClient(core.ScopeRead)

	init := session.InitializeResult()
	if init == nil || init.Capabilities == nil {
		t.Fatal("no initialize result")
	}
	if _, ok := init.Capabilities.Extensions[skills.ExtensionID]; !ok {
		t.Errorf("the server does not declare %s", skills.ExtensionID)
	}
	if !strings.Contains(init.Instructions, "skill://quotapulse/SKILL.md") {
		t.Errorf("the instructions do not point at the skill: %q", init.Instructions)
	}

	skill := theSkill(t, session)
	if skill.Frontmatter.Name() != "quotapulse" || !strings.Contains(skill.Frontmatter.Description(), "QuotaPulse") {
		t.Errorf("frontmatter: %v", skill.Frontmatter)
	}

	// Every file reads back as text with the size and the digest the
	// manifest promised, and SKILL.md's frontmatter is the one listed — by
	// the extension's own verifier, which is what a client runs.
	resources, ok := skill.Resources.List()
	if !ok || len(resources) < 2 {
		t.Fatalf("manifest: %v", skill.Resources)
	}
	var skillMD []byte
	for _, r := range resources {
		result, err := session.ReadResource(ctx, &sdk.ReadResourceParams{URI: r.URI})
		if err != nil {
			t.Fatalf("%s: %v", r.URI, err)
		}
		if len(result.Contents) != 1 || result.Contents[0].Text == "" || result.Contents[0].MIMEType != "text/markdown" {
			t.Fatalf("%s came back as %+v", r.URI, result.Contents)
		}
		content := []byte(result.Contents[0].Text)
		if err := skills.VerifyResource(skill, r.URI, content); err != nil {
			t.Errorf("%s does not verify: %v", r.URI, err)
		}
		if r.URI == skill.URI {
			skillMD = content
		}
	}
	if skillMD == nil {
		t.Fatal("the manifest does not include SKILL.md")
	}
	if err := skills.VerifySkillMD(skill, skillMD); err != nil {
		t.Errorf("SKILL.md against its entry: %v", err)
	}

	// …and the manifest is exactly the repository's directory: the same
	// files, the same bytes. The binary embeds .agents/skills/quotapulse;
	// this is what fails if the two drift apart.
	served := map[string]bool{}
	for _, r := range resources {
		served[strings.TrimPrefix(r.URI, "skill://quotapulse/")] = true
	}
	repo := filepath.Join("..", "..", ".agents", "skills", "quotapulse")
	err := filepath.WalkDir(repo, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(repo, p)
		if !served[rel] {
			t.Errorf("%s is in the repository but not served", rel)
			return nil
		}
		delete(served, rel)
		onDisk, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		uri := "skill://quotapulse/" + rel
		if err := skills.VerifyResource(skill, uri, onDisk); err != nil {
			t.Errorf("%s on disk differs from what is served: %v", rel, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for left := range served {
		t.Errorf("%s is served but is not in .agents/skills/quotapulse", left)
	}

	// A client without the extension still finds the files as resources.
	plain := w.connect(core.ScopeRead)
	listed, err := plain.ListResources(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var uris []string
	for _, r := range listed.Resources {
		uris = append(uris, r.URI)
	}
	if len(uris) != len(resources) {
		t.Errorf("resources listed for a plain client: %v", uris)
	}
}

func TestATokenThatCannotReadIsOfferedNoSkill(t *testing.T) {
	w := newWorld(t)
	session := w.connectSkillClient(core.ScopeIngest)
	if init := session.InitializeResult(); init.Capabilities != nil {
		if _, ok := init.Capabilities.Extensions[skills.ExtensionID]; ok {
			t.Error("the skill is declared to a token without the read scope")
		}
	}
	if _, err := skills.ListPage(ctx, session, nil, nil); err == nil {
		t.Error("skills/list answered a token without the read scope")
	}
	if listed, err := session.ListResources(ctx, nil); err != nil || len(listed.Resources) != 0 {
		t.Errorf("resources for an ingest-only token: %v %v", listed, err)
	}
}
