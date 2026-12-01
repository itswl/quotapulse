package main

// The command line as a door onto a running QuotaPulse: an agent in a
// shell, or a script, calls the same operations MCP offers, with the same
// key.
//
//	quotapulse ops                     what this key may call
//	quotapulse ops NAME                one operation: what it does, its input
//	quotapulse call NAME [JSON]        call it; JSON may also come on stdin
//
// The server and the key come from QUOTAPULSE_URL and QUOTAPULSE_TOKEN, or
// --url and --token.

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"
)

// stdout is where answers go; a test listens in.
var stdout io.Writer = os.Stdout

type remote struct {
	url, token, lang string
	out              io.Writer
	client           *http.Client
}

func remoteFlags(name string, args []string) (*remote, []string, error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	r := &remote{out: stdout, client: &http.Client{Timeout: 70 * time.Second}}
	fs.StringVar(&r.url, "url", os.Getenv("QUOTAPULSE_URL"), "the server, e.g. https://pulse.example (QUOTAPULSE_URL)")
	fs.StringVar(&r.token, "token", os.Getenv("QUOTAPULSE_TOKEN"), "an agent's key (QUOTAPULSE_TOKEN)")
	fs.StringVar(&r.lang, "lang", "", "en or zh: the language words in the answer are written in")
	if err := fs.Parse(args); err != nil {
		return nil, nil, err
	}
	r.url = strings.TrimRight(strings.TrimSpace(r.url), "/")
	if r.url == "" || r.token == "" {
		return nil, nil, errors.New("say which server and which key: set QUOTAPULSE_URL and QUOTAPULSE_TOKEN, or pass --url and --token")
	}
	return r, fs.Args(), nil
}

func (r *remote) request(method, path string, body []byte) (int, http.Header, []byte, error) {
	req, err := http.NewRequest(method, r.url+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+r.token)
	req.Header.Set("Content-Type", "application/json")
	if r.lang != "" {
		req.Header.Set("X-QuotaPulse-Lang", r.lang)
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, raw, err
}

// refusal turns an error answer into an error that reads well in a shell.
func refusal(status int, raw []byte) error {
	var body struct {
		Error struct {
			Code, Message, Hint string
		}
	}
	if json.Unmarshal(raw, &body) != nil || body.Error.Message == "" {
		return fmt.Errorf("HTTP %d: %s", status, strings.TrimSpace(string(raw)))
	}
	msg := body.Error.Code + ": " + body.Error.Message
	if body.Error.Hint != "" {
		msg += "\n  " + body.Error.Hint
	}
	return errors.New(msg)
}

func runOps(args []string) error {
	r, rest, err := remoteFlags("ops", args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		status, _, raw, err := r.request("GET", "/api/v1/ops/"+rest[0], nil)
		if err != nil {
			return err
		}
		if status != http.StatusOK {
			return refusal(status, raw)
		}
		var pretty bytes.Buffer
		_ = json.Indent(&pretty, raw, "", "  ")
		fmt.Fprintln(r.out, pretty.String())
		return nil
	}
	status, _, raw, err := r.request("GET", "/api/v1/ops", nil)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return refusal(status, raw)
	}
	var listing struct {
		Items []struct {
			Name, Title, Group, Grant string
			Effect                    string
		}
		You struct{ Name string }
	}
	if err := json.Unmarshal(raw, &listing); err != nil {
		return err
	}
	sort.SliceStable(listing.Items, func(i, j int) bool { return listing.Items[i].Group < listing.Items[j].Group })
	fmt.Fprintf(r.out, "%s may call %d operations:\n", listing.You.Name, len(listing.Items))
	group := ""
	for _, op := range listing.Items {
		if op.Group != group {
			group = op.Group
			fmt.Fprintf(r.out, "\n%s\n", group)
		}
		mark := ""
		switch {
		case op.Grant == "proposal":
			mark = "  (by proposal: the person decides)"
		case op.Effect == "destroy":
			mark = "  (removes for good)"
		}
		fmt.Fprintf(r.out, "  %-20s %s%s\n", op.Name, op.Title, mark)
	}
	return nil
}

func runCall(args []string, stdin io.Reader) error {
	r, rest, err := remoteFlags("call", args)
	if err != nil {
		return err
	}
	if len(rest) == 0 {
		return errors.New("which operation? quotapulse ops lists them")
	}
	name, input := rest[0], []byte("{}")
	switch {
	case len(rest) > 1:
		input = []byte(strings.Join(rest[1:], " "))
	case stdin != nil:
		if file, ok := stdin.(*os.File); !ok || !isTerminal(file) {
			if piped, err := io.ReadAll(stdin); err == nil && len(bytes.TrimSpace(piped)) > 0 {
				input = piped
			}
		}
	}
	if !json.Valid(input) {
		return fmt.Errorf("the input must be JSON, such as '{\"meter\": \"OpenRouter\"}'")
	}
	status, header, raw, err := r.request("POST", "/api/v1/ops/"+name, input)
	if err != nil {
		return err
	}
	if status >= 300 {
		return refusal(status, raw)
	}
	var pretty bytes.Buffer
	if json.Indent(&pretty, raw, "", "  ") != nil {
		pretty.Write(raw)
	}
	fmt.Fprintln(r.out, pretty.String())
	switch header.Get("X-QuotaPulse-Outcome") {
	case "proposed":
		fmt.Fprintln(os.Stderr, "proposed: nothing has changed yet; the person decides")
	case "rehearsed":
		fmt.Fprintln(os.Stderr, "rehearsed: nothing was changed")
	}
	return nil
}

// isTerminal reports whether a file is a terminal rather than a pipe, so a
// bare `quotapulse call attention` does not wait for input nobody will type.
func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
