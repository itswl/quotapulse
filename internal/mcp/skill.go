package mcp

// The QuotaPulse skill over the Skills extension (SEP-2640). A client that
// speaks it sees one skill, quotapulse, whose manifest lists SKILL.md and
// its references with sizes and SHA-256 digests, and reads each file back
// as an ordinary resource. A client that does not still sees the resources,
// and the server instructions say where they are. The files are the ones in
// .agents/skills/quotapulse, embedded; nothing here is a second copy.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/extensions/skills"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"go.yaml.in/yaml/v3"

	"github.com/itswl/quotapulse"
)

const (
	skillName = "quotapulse"
	// skillURI is SKILL.md's; in the extension a skill is named by it.
	skillURI = "skill://" + skillName + "/SKILL.md"
)

// servedSkill is the skill as the server offers it: the entry a client
// holds and verifies against, and the bytes behind each resource URI.
type servedSkill struct {
	entry *skills.Skill
	files map[string][]byte
}

// loadSkill reads the skill once: it is embedded, so it does not change
// while the server runs.
var loadSkill = sync.OnceValues(func() (*servedSkill, error) {
	return readSkill(quotapulse.Skill())
})

func readSkill(fsys fs.FS) (*servedSkill, error) {
	content, err := fs.ReadFile(fsys, "SKILL.md")
	if err != nil {
		return nil, err
	}
	frontmatter, err := frontmatterOf(content)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", skillURI, err)
	}
	s := &servedSkill{files: map[string][]byte{}}
	var resources []*skills.Resource
	err = fs.WalkDir(fsys, ".", func(file string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(fsys, file)
		if err != nil {
			return err
		}
		uri := "skill://" + skillName + "/" + path.Clean(file)
		digest := sha256.Sum256(data)
		resources = append(resources, &skills.Resource{
			URI: uri, Digest: fmt.Sprintf("sha256:%x", digest), Size: int64(len(data)),
		})
		s.files[uri] = data
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(resources, func(i, j int) bool { return resources[i].URI < resources[j].URI })
	s.entry = &skills.Skill{URI: skillURI, Frontmatter: frontmatter, Resources: skills.StaticResources(resources...)}
	return s, nil
}

// frontmatterOf reads the YAML block between the --- lines into
// JSON-compatible values, the way the extension's own verifier does, so
// that a client's check of SKILL.md against the listed frontmatter passes.
func frontmatterOf(content []byte) (skills.Frontmatter, error) {
	text := bytes.ReplaceAll(content, []byte("\r\n"), []byte("\n"))
	if !bytes.HasPrefix(text, []byte("---\n")) {
		return nil, fmt.Errorf("SKILL.md must begin with YAML frontmatter")
	}
	end := bytes.Index(text[4:], []byte("\n---\n"))
	if end < 0 && bytes.HasSuffix(text, []byte("\n---")) {
		end = len(text) - 8
	}
	if end < 0 {
		return nil, fmt.Errorf("SKILL.md frontmatter has no closing delimiter")
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(text[4:4+end], &doc); err != nil {
		return nil, err
	}
	keepTimestamps(&doc)
	var fields map[string]any
	if err := doc.Decode(&fields); err != nil {
		return nil, err
	}
	if len(fields) == 0 {
		return nil, fmt.Errorf("SKILL.md frontmatter is empty")
	}
	return skills.Frontmatter(fields), nil
}

// keepTimestamps leaves a date in the frontmatter the string it was
// written as: a verifier reads it as one, and a date there is a label.
func keepTimestamps(node *yaml.Node) {
	if node.Kind == yaml.ScalarNode && node.Tag == "!!timestamp" {
		node.Tag = "!!str"
	}
	for _, child := range node.Content {
		keepTimestamps(child)
	}
}

// declare adds the Skills extension to the capabilities a server is about
// to be created with.
func (s *servedSkill) declare(caps *sdk.ServerCapabilities) {
	caps.AddExtension(skills.ExtensionID, nil)
}

// serve registers the files as resources and, over them, the extension's
// skills/list and skills/get. The server must have been created with the
// capabilities declare added.
func (s *servedSkill) serve(server *sdk.Server) error {
	resources, _ := s.entry.Resources.List()
	for _, r := range resources {
		s.addResource(server, r.URI)
	}
	// The spec's interoperability baseline: every client accepts at least
	// this much per skill.
	return skills.Add(server, []*skills.Skill{s.entry}, &skills.ServerOptions{Limits: skills.BaselineLimits()})
}

func (s *servedSkill) addResource(server *sdk.Server, uri string) {
	file := strings.TrimPrefix(uri, "skill://"+skillName+"/")
	data := s.files[uri]
	resource := &sdk.Resource{URI: uri, Name: skillName + ": " + file, MIMEType: "text/markdown"}
	if file == "SKILL.md" {
		resource.Name, resource.Description = skillName, s.entry.Frontmatter.Description()
	} else {
		resource.Description = "Part of the " + skillName + " skill; read " + skillURI + " first."
	}
	server.AddResource(resource, func(context.Context, *sdk.ReadResourceRequest) (*sdk.ReadResourceResult, error) {
		return &sdk.ReadResourceResult{Contents: []*sdk.ResourceContents{{
			URI: uri, MIMEType: "text/markdown", Text: string(data),
		}}}, nil
	})
}
