// Package urlscheme encodes only validated, typed Things operations.
package urlscheme

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"os/exec"
	"runtime"
	"strings"

	"github.com/mattt/things-cli/internal/domain"
)

type Dispatcher interface {
	Dispatch(context.Context, string) error
}

type System struct{}

func (System) Dispatch(ctx context.Context, value string) error {
	if runtime.GOOS != "darwin" {
		return domain.E("platform_unsupported", "Things URL dispatch requires macOS.", 5)
	}
	return runDispatch(dispatchCommand(ctx, value))
}

// runDispatch separates two kinds of failure. If the helper cannot start, it
// cannot have sent the URL, so the failure is definite. After the helper starts,
// Launch Services can deliver the URL even when the helper reports an error, so
// every later failure is uncertain. Both keep the process error as detail.
func runDispatch(command *exec.Cmd) error {
	stderr := &limitedBuffer{limit: 1024}
	if command.Stderr == nil {
		command.Stderr = stderr
	}
	if err := command.Start(); err != nil {
		return domain.E("not_dispatched", "The URL dispatch helper could not start. No write was sent. Check sandbox permissions for /usr/bin/osascript.", 6).WithDetail(err.Error())
	}
	if err := command.Wait(); err != nil {
		detail := err.Error()
		if output := strings.TrimSpace(stderr.String()); output != "" {
			detail += ": " + output
		}
		return domain.E("dispatch_failed", "The Things URL could not be dispatched. The result is uncertain; inspect the operation.", 7).WithDetail(detail)
	}
	return nil
}

// limitedBuffer keeps the first bytes of helper diagnostics and discards the
// rest, so a noisy helper cannot grow an operation record without bound. It
// does not embed bytes.Buffer, whose ReadFrom would bypass the limit.
type limitedBuffer struct {
	buffer bytes.Buffer
	limit  int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.limit - b.buffer.Len(); room > 0 {
		b.buffer.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string { return b.buffer.String() }

// The fixed script calls Launch Services through AppKit. The URL travels only
// through a pipe, never through process arguments or a temporary file. The only
// argument selects whether Things comes to the front.
//
// The options variant of openURLs is deprecated, but unlike its replacement it
// returns synchronously, so failures are reported the same way as openURL.
const dispatchScript = `ObjC.import('AppKit');
function run(argv) {
    var data = $.NSFileHandle.fileHandleWithStandardInput.readDataToEndOfFile;
    var value = $.NSString.alloc.initWithDataEncoding(data, $.NSUTF8StringEncoding);
    var url = $.NSURL.URLWithString(value);
    var options = $.NSWorkspaceLaunchDefault;
    if (argv[0] !== 'activate') {
        options |= $.NSWorkspaceLaunchWithoutActivation;
    }
    if (url.isNil() || url.scheme.isNil() || !` + openURL + `) {
        throw new Error('URL dispatch failed');
    }
}`

const openURL = `$.NSWorkspace.sharedWorkspace.openURLsWithAppBundleIdentifierOptionsAdditionalEventParamDescriptorLaunchIdentifiers($.NSArray.arrayWithObject(url), $(), options, $(), $())`

// Activation reports whether dispatching value should bring Things to the
// front. Only show URLs reveal an item on purpose; writes stay in the
// background so they do not take focus from the app in use.
func activation(value string) string {
	if strings.HasPrefix(value, "things:///show?") {
		return "activate"
	}
	return "background"
}

func dispatchCommand(ctx context.Context, value string) *exec.Cmd {
	command := exec.CommandContext(ctx, "/usr/bin/osascript", "-l", "JavaScript", "-e", dispatchScript, activation(value))
	command.Stdin = strings.NewReader(value)
	return command
}

func encode(command string, q url.Values) string {
	return "things:///" + command + "?" + strings.ReplaceAll(q.Encode(), "+", "%20")
}

func Show(id string) string { return encode("show", url.Values{"id": {id}}) }

type object struct {
	Type       string         `json:"type"`
	Attributes map[string]any `json:"attributes"`
}

func attrs(p domain.Patch) map[string]any {
	a := map[string]any{}
	for _, f := range []struct {
		k string
		v *string
	}{
		{"title", p.Title},
		{"notes", p.Notes},
		{"when", p.When},
		{"deadline", p.Deadline},
		{"list-id", p.Project},
		{"area-id", p.Area},
		{"heading-id", p.Heading},
		{"completion-date", p.CompletionDate},
	} {
		if f.v != nil {
			a[f.k] = *f.v
		}
	}

	if p.Area != nil && p.Project == nil {
		delete(a, "area-id")
		a["list-id"] = *p.Area
	}
	if p.Reminder != nil && p.When != nil && *p.Reminder != "" {
		a["when"] = *p.When + "@" + *p.Reminder
	}
	if p.Tags != nil {
		a["tags"] = *p.Tags
	}
	if len(p.AddTags) > 0 {
		a["add-tags"] = strings.Join(p.AddTags, ",")
	}

	if p.Status != nil {
		switch *p.Status {
		case "completed":
			a["completed"] = true
		case "canceled":
			a["canceled"] = true
		case "incomplete":
			a["completed"] = false
			a["canceled"] = false
		}
	}

	if p.Checklist != nil {
		items := []object{}
		for _, i := range *p.Checklist {
			a := map[string]any{"title": i.Title}
			if i.Status == "completed" {
				a["completed"] = true
			}
			if i.Status == "canceled" {
				a["canceled"] = true
			}
			items = append(items, object{"checklist-item", a})
		}
		a["checklist-items"] = items
	}
	return a
}

func Build(r domain.Request, token string, callbacks map[string]string) (string, error) {
	command := "add"
	if r.Action == "create_project" {
		command = "add-project"
	}
	if r.Action == "update" {
		command = "update"
	}
	if r.Action == "update_project" {
		command = "update-project"
	}

	a := attrs(r.Patch)
	if command == "add-project" || command == "update-project" {
		delete(a, "list-id")
		if r.Patch.Area != nil {
			a["area-id"] = *r.Patch.Area
		}
	}

	q := url.Values{}
	if r.Action == "create_project" && len(r.Items) > 0 || r.Action == "create_todo" && r.Patch.Checklist != nil {
		command = "json"
		children := []object{}
		for _, i := range r.Items {
			typ := "to-do"
			if i.Kind == "heading" {
				typ = "heading"
			}
			children = append(children, object{typ, attrs(i.Patch)})
		}
		if len(children) > 0 {
			a["items"] = children
		}

		typ := "to-do"
		if r.Action == "create_project" {
			typ = "project"
		}
		b, err := json.Marshal([]object{{typ, a}})
		if err != nil {
			return "", err
		}
		q.Set("data", string(b))
	} else {
		for k, v := range a {
			switch x := v.(type) {
			case string:
				q.Set(k, x)
			case bool:
				if x {
					q.Set(k, "true")
				} else {
					q.Set(k, "false")
				}
			case []string:
				q.Set(k, strings.Join(x, ","))
			case []object:
				titles := []string{}
				for _, i := range x {
					titles = append(titles, i.Attributes["title"].(string))
				}
				q.Set(k, strings.Join(titles, "\n"))
			}
		}
	}

	if r.ID != "" {
		q.Set("id", r.ID)
	}
	if r.Action == "update" || r.Action == "update_project" {
		q.Set("auth-token", token)
	}
	for k, v := range callbacks {
		q.Set(k, v)
	}
	return encode(command, q), nil
}

func NormalizeID(value string) (string, error) {
	if !strings.HasPrefix(value, "things:") {
		return value, nil
	}
	u, err := url.Parse(value)
	if err != nil || u.Scheme != "things" || u.Path != "/show" || u.Query().Get("id") == "" {
		return "", domain.E("invalid_selector", "Use an item ID, an ID prefix, or a Things item link.", 2)
	}
	return u.Query().Get("id"), nil
}
