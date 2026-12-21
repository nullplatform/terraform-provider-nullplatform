package nullplatform

// A package's commands are carried out by the platform, not here. Installing,
// configuring and their undoing are one route each: the provider sends what it
// was asked, and the platform runs the manifest the package's version keeps.
// It places every component at its resource type's API, records what it made
// and removes it, as whoever the provider is configured as.
//
// What only the caller's machine can do is handed back. A run that reaches it
// answers `pending` with the work, the caller does it and sends the same
// request again with the run so far, until the run is `done` or `failed`. For
// these four commands the work is: fetch the source the version pins and run
// one task of the package there with mise (a hook of its manifest), give the
// key a manifest asks for, or simply ask again. Nothing here knows what a
// manifest says: no resource types, no components, no hooks, no order.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

const (
	PACKAGE_INSTALL_PATH     = "/package_installations/install"
	PACKAGE_UNINSTALL_PATH   = "/package_installations/uninstall"
	PACKAGE_CONFIGURE_PATH   = "/package_configurations/configure"
	PACKAGE_UNCONFIGURE_PATH = "/package_configurations/unconfigure"
)

// packageRunAnswer is what a run's route answers.
type packageRunAnswer struct {
	Status string         `json:"status"`
	Result map[string]any `json:"result"`
	Error  string         `json:"error"`
	Notes  []string       `json:"notes"`
	Work   map[string]any `json:"work"`
	Run    struct {
		// Journal goes back exactly as it was handed out: it is sealed, and one
		// that was changed is refused.
		Journal json.RawMessage `json:"journal"`
	} `json:"run"`
}

// packageRunMaxCalls is how many times one command asks its route before it
// gives up: far more than any manifest needs, so a run that never ends is an
// error and not an apply that never returns.
var packageRunMaxCalls = 1000

// errPackageRunNeedsKey is what a run that asks for the key is told when the
// provider has none to give.
const errPackageRunNeedsKey = "the package's manifest carries ${api_key}, and the provider has no API key to give: configure it with `api_key` (or NULLPLATFORM_API_KEY)"

// RunPackageCommand carries one command of a package out: it asks the route,
// does the work a pending answer hands out and asks again with the run so far,
// until the run ends. It answers what the command did. A run that failed is an
// error, worded by the platform, and what it did before stopping is answered
// beside it.
func (c *NullClient) RunPackageCommand(ctx context.Context, path string, body map[string]any) (map[string]any, error) {
	sent := map[string]any{}
	for key, value := range body {
		sent[key] = value
	}
	machine := &packageRunMachine{ctx: ctx, client: c, runners: map[string]*packageTaskRunner{}}
	defer machine.close()

	for calls := 0; calls < packageRunMaxCalls; calls++ {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("POST %s was interrupted: what it did so far is recorded, apply again: %w", path, err)
		}
		got, err := c.askPackageRun(path, sent)
		if err != nil {
			return nil, err
		}
		for _, note := range got.Notes {
			log.Printf("[INFO] %s: %s", path, strings.TrimSpace(note))
		}
		switch got.Status {
		case "done":
			return got.Result, nil
		case "failed":
			reason := got.Error
			if reason == "" {
				reason = "the run failed, and the platform did not say why"
			}
			// The reason is one line. What the task that failed wrote before it
			// is only on this machine: it goes with the error.
			return got.Result, errors.New(reason + machine.failed)
		case "pending":
		default:
			return nil, fmt.Errorf("POST %s answered a run that is %q, which this version of the provider does not know: upgrade the provider", path, got.Status)
		}

		kind, _ := got.Work["kind"].(string)
		carried := map[string]any{"journal": got.Run.Journal}
		switch kind {
		case "continue":
			// The run only handed itself back to go on in a new request.
		case "api_key":
			if _, given := sent["api_key"]; given {
				return nil, errors.New("the run asked for the key again after it was given: nothing more was sent")
			}
			if c.ApiKey == "" {
				return nil, errors.New(errPackageRunNeedsKey)
			}
			sent["api_key"] = c.ApiKey
		default:
			did := map[string]any{"kind": kind}
			value, err := machine.do(kind, got.Work)
			if err != nil {
				// The run is told, so it ends as it must: what it already did is
				// recorded, and its answer says why it stopped.
				did["error"] = err.Error()
			} else {
				did["value"] = value
			}
			carried["answer"] = did
		}
		sent["run"] = carried
	}
	return nil, fmt.Errorf("POST %s did not end in %d calls: what it did so far is recorded, apply again", path, packageRunMaxCalls)
}

// askPackageRun sends the command and reads the run's answer.
func (c *NullClient) askPackageRun(path string, body map[string]any) (*packageRunAnswer, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("error encoding the request of POST %s: %v", path, err)
	}
	res, err := c.MakeRequest(http.MethodPost, path, bytes.NewBuffer(payload))
	if err != nil {
		return nil, fmt.Errorf("error making POST request to %s: %v", path, err)
	}
	defer res.Body.Close()

	raw, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, fmt.Errorf("error reading the answer of POST %s: %v", path, err)
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		var refused ErrorResponse
		if err := json.Unmarshal(raw, &refused); err == nil && refused.Message != "" {
			return nil, fmt.Errorf("API error on POST %s: %s", path, refused.Message)
		}
		return nil, fmt.Errorf("error on POST %s, got status code: %d, body: %s", path, res.StatusCode, string(raw))
	}
	got := &packageRunAnswer{}
	if err := json.Unmarshal(raw, got); err != nil {
		return nil, fmt.Errorf("POST %s answered something that is not a run: %v", path, err)
	}
	return got, nil
}

// packageRunMachine is what the machine Terraform runs on does for a run: the
// sources it fetched, each with the tasks of one version.
type packageRunMachine struct {
	ctx    context.Context
	client *NullClient
	// runners is the source of each version the run readied, by the name the
	// run gave it. They are removed when the command ends.
	runners map[string]*packageTaskRunner
	// failed is what the last task that failed wrote, when it wrote more than
	// its last line: worded to follow the reason the run stopped for.
	failed string
}

// close removes every source the run fetched.
func (m *packageRunMachine) close() {
	for _, runner := range m.runners {
		os.RemoveAll(runner.root)
	}
}

// do is the work a run hands out, done on this machine. What it answers goes
// back to the run.
func (m *packageRunMachine) do(kind string, work map[string]any) (any, error) {
	switch kind {
	case "runner":
		return nil, m.ready(work)
	case "task":
		return m.task(work)
	}
	return nil, fmt.Errorf("the run asked the machine Terraform runs on for %q, which the provider does not do: run this command of the package with the np CLI", kind)
}

// ready fetches the source one version pins, once: the commit the package was
// published from, where its tasks are.
func (m *packageRunMachine) ready(work map[string]any) error {
	name, _ := work["runner"].(string)
	if _, has := m.runners[name]; has {
		return nil
	}
	source, _ := work["source"].(map[string]any)
	if source == nil {
		return errors.New("the run asked for the tasks of the package's own directory, and Terraform has none: the version must pin its source, so publish the package again")
	}
	url, _ := source["url"].(string)
	reference, _ := source["reference"].(string)
	inside, _ := source["path"].(string)
	runner, err := fetchPackageSource(m.ctx, url, reference, inside)
	if err != nil {
		return fmt.Errorf("the package's tasks run its own source, and %v. The machine that runs Terraform needs git and read access to that repository. Set `no_hooks` to leave out what the tasks make", err)
	}
	m.runners[name] = runner
	return nil
}

// task runs one task of the package and answers what the task said.
func (m *packageRunMachine) task(work map[string]any) (any, error) {
	name, _ := work["runner"].(string)
	runner, readied := m.runners[name]
	if !readied {
		return nil, fmt.Errorf("the run asked for a task of %q, whose source it never asked to ready", name)
	}
	task, _ := work["task"].(string)
	if task == "" || strings.HasPrefix(task, "-") {
		// It is handed to mise as it is: a name that reads as an option is not one.
		return nil, fmt.Errorf("%q is not the name of a task", task)
	}

	env := map[string]string{}
	given, _ := work["env"].(map[string]any)
	for key, value := range given {
		env[key] = fmt.Sprint(value)
	}
	// What lets a task call the API as whoever the provider is configured as.
	if m.client.ApiKey != "" {
		env["NP_API_KEY"] = m.client.ApiKey
	}
	if m.client.Token.AccessToken != "" {
		env["NP_TOKEN"] = m.client.Token.AccessToken
	}
	env["NP_API_URL"] = "https://" + m.client.ApiURL

	said, wrote, err := runner.run(m.ctx, task, env)
	if err != nil {
		if wrote = strings.TrimSpace(wrote); strings.Contains(wrote, "\n") {
			if len(wrote) > 4096 {
				wrote = wrote[len(wrote)-4096:]
			}
			m.failed = fmt.Sprintf("\n\nWhat the task %s wrote:\n%s", task, wrote)
		}
		return nil, err
	}
	return map[string]any{"id": said.ID, "created": said.Created, "outputs": said.Outputs}, nil
}

// packageTaskRunner is the source of one version, fetched: root is the
// directory made for it, source the package's directory inside the checkout.
type packageTaskRunner struct {
	root     string
	checkout string
	source   string
}

// packageGit runs git in dir and answers the last line it printed when it
// fails. It never asks for a credential: a machine that cannot read the
// repository says so and ends.
func packageGit(ctx context.Context, dir string, args ...string) error {
	if _, err := exec.LookPath("git"); err != nil {
		return errors.New("git is not on the PATH")
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=https:ssh:git:file")
	out, err := cmd.CombinedOutput()
	if err != nil {
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		reason := strings.TrimSpace(lines[len(lines)-1])
		if reason == "" {
			reason = err.Error()
		}
		return errors.New(reason)
	}
	return nil
}

// fetchPackageSource fetches the repository at the commit a version pins into
// a directory of its own. Only that commit is fetched, not the repository's
// history.
func fetchPackageSource(ctx context.Context, url, reference, inside string) (*packageTaskRunner, error) {
	if url == "" || reference == "" || strings.HasPrefix(reference, "-") || strings.HasPrefix(url, "-") {
		return nil, fmt.Errorf("the package's source says %q at %q, which is not a repository at a commit", url, reference)
	}
	root, err := os.MkdirTemp("", "np-package-source-*")
	if err != nil {
		return nil, err
	}
	// The real path: mise does not trust a directory by a link to it.
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	checkout := filepath.Join(root, "source")
	steps := []struct {
		dir  string
		args []string
	}{
		{root, []string{"init", "-q", "source"}},
		{checkout, []string{"fetch", "-q", "--depth", "1", url, reference}},
		{checkout, []string{"-c", "advice.detachedHead=false", "checkout", "-q", "FETCH_HEAD"}},
	}
	for _, step := range steps {
		if err := packageGit(ctx, step.dir, step.args...); err != nil {
			os.RemoveAll(root)
			return nil, fmt.Errorf("%s at %s could not be fetched: %v", url, reference, err)
		}
	}
	// Never outside what was fetched.
	at := filepath.Join(checkout, filepath.FromSlash(path.Clean("/" + filepath.ToSlash(inside))[1:]))
	if info, err := os.Stat(at); err != nil || !info.IsDir() {
		os.RemoveAll(root)
		return nil, fmt.Errorf("the package's source, %s at %s, has no directory %s", url, reference, inside)
	}
	return &packageTaskRunner{root: root, checkout: checkout, source: at}, nil
}

// packageTaskAnswer is what a task says of what it did.
type packageTaskAnswer struct {
	// ID is what the task made where it lives, to find it again.
	ID string
	// Created is true when the task made it in this run. Nothing is taken as
	// made unless the task says so.
	Created bool
	// Outputs is what the task noted: recorded, and read by nothing of the
	// manifest.
	Outputs map[string]any
}

// run executes one task of the package with mise, in the package's directory
// of the fetched source, and reads its answer. It also answers what the task
// wrote.
func (r *packageTaskRunner) run(ctx context.Context, task string, env map[string]string) (packageTaskAnswer, string, error) {
	if _, err := exec.LookPath("mise"); err != nil {
		return packageTaskAnswer{}, "", errors.New("mise is not on the PATH of the machine that runs Terraform, and the package's tasks run with it: install it (https://mise.jdx.dev), or set `no_hooks` to leave out what the tasks make")
	}
	// The file the task answers in: emptied for each task. It is in a directory
	// made for this run, so writing it cannot fail; a task that removes it said
	// nothing.
	output := filepath.Join(r.root, "output")
	_ = os.WriteFile(output, nil, 0o600)

	full := os.Environ()
	keys := make([]string, 0, len(env))
	for key := range env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		full = append(full, key+"="+env[key])
	}
	// Where the task answers, and where the package's source is, for a task
	// that names a file of it in full.
	full = append(full, "NP_OUTPUT="+output, "NP_SOURCE="+r.source)

	var said bytes.Buffer
	cmd := exec.CommandContext(ctx, "mise", "run", task)
	cmd.Dir = r.source
	// mise is told to trust the package's source: its mise.toml is the one of a
	// tree that was just fetched, which nobody trusted on this machine.
	cmd.Env = trustingPackageSource(full, r.checkout)
	cmd.Stdout = &said
	cmd.Stderr = &said
	err := cmd.Run()
	log.Printf("[INFO] hook %s:\n%s", task, said.String())
	if err != nil {
		// The reason is the task's own last line, as the package words it. A
		// task that says nothing leaves how it ended.
		if last := lastLineOfTask(said.String()); last != "" {
			return packageTaskAnswer{}, said.String(), errors.New(last)
		}
		return packageTaskAnswer{}, said.String(), fmt.Errorf("the task %s failed: %v", task, err)
	}
	raw, _ := os.ReadFile(output)
	answer, err := readPackageTaskAnswer(string(raw))
	return answer, said.String(), err
}

// trustingPackageSource answers env with dir added to the directories mise is
// told to trust, for the task started with it and nothing after: nothing is
// written to what mise remembers of the machine. What the machine already
// trusts stays trusted.
func trustingPackageSource(env []string, dir string) []string {
	const trusted = "MISE_TRUSTED_CONFIG_PATHS"
	out := make([]string, 0, len(env)+1)
	paths := []string{}
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, trusted+"="); ok {
			// The last one said is the one a process reads.
			paths = filepath.SplitList(value)
			continue
		}
		out = append(out, entry)
	}
	paths = append(paths, dir)
	return append(out, trusted+"="+strings.Join(paths, string(os.PathListSeparator)))
}

// lastLineOfTask is the last line the task itself wrote: what mise adds about
// the failure is left out.
func lastLineOfTask(said string) string {
	lines := strings.Split(said, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" || strings.HasPrefix(line, "mise ") || (strings.HasPrefix(line, "[") && strings.Contains(line, "] ERROR ")) {
			continue
		}
		if len(line) > 512 {
			line = line[:512]
		}
		return line
	}
	return ""
}

// readPackageTaskAnswer is what the task wrote to the file NP_OUTPUT names:
// one JSON object (`id`, `created`, `outputs`), or one `key=value` a line,
// where `id` and `created` are of what the task made and every other key is an
// output. A blank line or one starting with `#` is ignored.
func readPackageTaskAnswer(raw string) (packageTaskAnswer, error) {
	answer := packageTaskAnswer{Outputs: map[string]any{}}
	text := strings.TrimSpace(raw)
	if strings.HasPrefix(text, "{") {
		var doc struct {
			ID      any            `json:"id"`
			Created bool           `json:"created"`
			Outputs map[string]any `json:"outputs"`
		}
		// UseNumber, so an id written as a number is the id as it was written.
		dec := json.NewDecoder(strings.NewReader(text))
		dec.UseNumber()
		if err := dec.Decode(&doc); err != nil {
			return packageTaskAnswer{}, fmt.Errorf("the task wrote to NP_OUTPUT something that starts as JSON and is not: %v", err)
		}
		if doc.ID != nil {
			answer.ID = fmt.Sprint(doc.ID)
		}
		answer.Created = doc.Created
		if doc.Outputs != nil {
			answer.Outputs = doc.Outputs
		}
		return answer, nil
	}
	for _, full := range strings.Split(raw, "\n") {
		line := strings.TrimRight(full, "\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		if !ok || key == "" {
			return packageTaskAnswer{}, fmt.Errorf("the task wrote %q to NP_OUTPUT: an answer is one `key=value` a line, or one JSON object", line)
		}
		switch key {
		case "id":
			answer.ID = strings.TrimSpace(value)
		case "created":
			answer.Created = strings.TrimSpace(value) == "true"
		default:
			answer.Outputs[key] = value
		}
	}
	return answer, nil
}
