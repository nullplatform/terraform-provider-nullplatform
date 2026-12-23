package nullplatform

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runAPI answers a run's route with one scripted answer per call, in order,
// and keeps every body it was sent.
func runAPI(t *testing.T, answers ...string) (*NullClient, *[]map[string]any) {
	t.Helper()
	sent := &[]map[string]any{}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := map[string]any{}
		_ = json.Unmarshal(raw, &body)
		*sent = append(*sent, body)
		call := len(*sent) - 1
		if call >= len(answers) {
			call = len(answers) - 1
		}
		if status, rest, coded := strings.Cut(answers[call], " "); coded && len(status) == 3 {
			w.WriteHeader(int(status[0]-'0')*100 + int(status[1]-'0')*10 + int(status[2]-'0'))
			_, _ = w.Write([]byte(rest))
			return
		}
		_, _ = w.Write([]byte(answers[call]))
	}))
	t.Cleanup(server.Close)
	return newTestClient(server), sent
}

// packageSource is a repository with one commit: a package in pkg/ whose
// tasks are the scripts of pkg/tasks, and the commit it is at.
func packageSource(t *testing.T, tasks map[string]string) (url, commit string) {
	t.Helper()
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, "pkg", "tasks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "pkg", "mise.toml"), []byte("[tasks]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, script := range tasks {
		if err := os.WriteFile(filepath.Join(repo, "pkg", "tasks", name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("config", "uploadpack.allowAnySHA1InWant", "true")
	git("add", ".")
	git("commit", "-q", "-m", "package")
	return "file://" + repo, git("rev-parse", "HEAD")
}

// stubMise puts a mise on the PATH that runs a task the way the real one does
// for these packages: `mise run <task>` is ./tasks/<task> of the directory it
// is started in. What mise was told to trust is kept beside the task's log.
func stubMise(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	script := "#!/bin/sh\n[ \"$1\" = run ] || exit 2\nexec sh \"./tasks/$2\"\n"
	if err := os.WriteFile(filepath.Join(bin, "mise"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// withoutOnPath leaves the PATH with every directory that holds one of the
// tools taken out.
func withoutOnPath(t *testing.T, tools ...string) {
	t.Helper()
	var kept []string
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		has := false
		for _, tool := range tools {
			if _, err := os.Stat(filepath.Join(dir, tool)); err == nil {
				has = true
			}
		}
		if !has {
			kept = append(kept, dir)
		}
	}
	t.Setenv("PATH", strings.Join(kept, string(os.PathListSeparator)))
}

func pending(work string) string {
	return `{"status":"pending","work":` + work + `,"run":{"journal":[{"step":1},{"seal":"abc"}]}}`
}

func TestRunPackageCommand_ADoneRunAnswersWhatItDid(t *testing.T) {
	client, sent := runAPI(t, `{"status":"done","result":{"installation_id":"inst-1"},"notes":["  placed 2 components"]}`)

	result, err := client.RunPackageCommand(context.Background(), PACKAGE_INSTALL_PATH, map[string]any{"nrn": "organization=1", "slug": "flags"})
	if err != nil || result["installation_id"] != "inst-1" {
		t.Fatalf("result = %v, err = %v", result, err)
	}
	if len(*sent) != 1 || (*sent)[0]["slug"] != "flags" || (*sent)[0]["run"] != nil {
		t.Errorf("sent %v, want the command once, with no run", *sent)
	}
}

func TestRunPackageCommand_AFailedRunIsAnErrorWithWhatItDidBefore(t *testing.T) {
	client, _ := runAPI(t, `{"status":"failed","error":"after_install, task workflow: the engine refused it","result":{"installation_id":"inst-1"}}`)

	result, err := client.RunPackageCommand(context.Background(), PACKAGE_INSTALL_PATH, nil)
	if err == nil || err.Error() != "after_install, task workflow: the engine refused it" {
		t.Fatalf("err = %v", err)
	}
	if result["installation_id"] != "inst-1" {
		t.Errorf("result = %v, want what the run did before it stopped", result)
	}
}

func TestRunPackageCommand_AFailureWithNoReasonStillSaysItFailed(t *testing.T) {
	client, _ := runAPI(t, `{"status":"failed"}`)

	if _, err := client.RunPackageCommand(context.Background(), PACKAGE_INSTALL_PATH, nil); err == nil || !strings.Contains(err.Error(), "did not say why") {
		t.Fatalf("err = %v", err)
	}
}

func TestRunPackageCommand_AStatusItDoesNotKnowAsksForAnUpgrade(t *testing.T) {
	client, _ := runAPI(t, `{"status":"queued"}`)

	if _, err := client.RunPackageCommand(context.Background(), PACKAGE_INSTALL_PATH, nil); err == nil || !strings.Contains(err.Error(), `a run that is "queued"`) {
		t.Fatalf("err = %v", err)
	}
}

func TestRunPackageCommand_ARefusalCarriesTheAPIMessage(t *testing.T) {
	client, _ := runAPI(t, `409 {"message":"this run cannot be continued: its journal is not the one the last answer handed out. Run the command again"}`)

	_, err := client.RunPackageCommand(context.Background(), PACKAGE_CONFIGURE_PATH, nil)
	if err == nil || err.Error() != "API error on POST /package_configurations/configure: this run cannot be continued: its journal is not the one the last answer handed out. Run the command again" {
		t.Fatalf("err = %v", err)
	}
}

func TestRunPackageCommand_AnErrorWithoutAMessageReportsStatusAndBody(t *testing.T) {
	client, _ := runAPI(t, `502 upstream down`)

	if _, err := client.RunPackageCommand(context.Background(), PACKAGE_INSTALL_PATH, nil); err == nil || !strings.Contains(err.Error(), "got status code: 502, body: upstream down") {
		t.Fatalf("err = %v", err)
	}
}

func TestRunPackageCommand_AnAnswerThatIsNotARunIsAnError(t *testing.T) {
	client, _ := runAPI(t, `<html>`)

	if _, err := client.RunPackageCommand(context.Background(), PACKAGE_INSTALL_PATH, nil); err == nil || !strings.Contains(err.Error(), "something that is not a run") {
		t.Fatalf("err = %v", err)
	}
}

func TestRunPackageCommand_TransportAndBodyFailuresAreErrors(t *testing.T) {
	if _, err := unreachableClient().RunPackageCommand(context.Background(), PACKAGE_INSTALL_PATH, nil); err == nil || !strings.Contains(err.Error(), "error making POST request") {
		t.Errorf("unreachable: err = %v", err)
	}
	if _, err := truncatedAPI(t, http.StatusOK).RunPackageCommand(context.Background(), PACKAGE_INSTALL_PATH, nil); err == nil || !strings.Contains(err.Error(), "error reading the answer") {
		t.Errorf("truncated: err = %v", err)
	}
	client, _ := runAPI(t, `{"status":"done"}`)
	if _, err := client.RunPackageCommand(context.Background(), PACKAGE_INSTALL_PATH, map[string]any{"meta": func() {}}); err == nil || !strings.Contains(err.Error(), "error encoding the request") {
		t.Errorf("unencodable: err = %v", err)
	}
}

func TestRunPackageCommand_AnInterruptedApplyStopsAsking(t *testing.T) {
	client, sent := runAPI(t, `{"status":"done"}`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := client.RunPackageCommand(ctx, PACKAGE_INSTALL_PATH, nil); err == nil || !strings.Contains(err.Error(), "was interrupted") {
		t.Fatalf("err = %v", err)
	}
	if len(*sent) != 0 {
		t.Errorf("sent %d requests after the apply was interrupted", len(*sent))
	}
}

// A run that hands itself back is asked again with its journal exactly as it
// was handed out, and with no answer: there was no work.
func TestRunPackageCommand_ARunThatHandsItselfBackIsAskedAgainWithItsJournal(t *testing.T) {
	client, sent := runAPI(t, pending(`{"kind":"continue"}`), `{"status":"done","result":{}}`)

	if _, err := client.RunPackageCommand(context.Background(), PACKAGE_INSTALL_PATH, map[string]any{"slug": "flags"}); err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(*sent) != 2 {
		t.Fatalf("sent %d requests, want 2", len(*sent))
	}
	carried, _ := (*sent)[1]["run"].(map[string]any)
	journal, _ := json.Marshal(carried["journal"])
	if string(journal) != `[{"step":1},{"seal":"abc"}]` || carried["answer"] != nil {
		t.Errorf("carried %v, want the journal as handed out and no answer", carried)
	}
	if (*sent)[1]["slug"] != "flags" {
		t.Errorf("the second request is not the same command: %v", (*sent)[1])
	}
}

func TestRunPackageCommand_ARunThatNeverEndsIsAnError(t *testing.T) {
	before := packageRunMaxCalls
	packageRunMaxCalls = 3
	t.Cleanup(func() { packageRunMaxCalls = before })
	client, sent := runAPI(t, pending(`{"kind":"continue"}`))

	if _, err := client.RunPackageCommand(context.Background(), PACKAGE_INSTALL_PATH, nil); err == nil || !strings.Contains(err.Error(), "did not end in 3 calls") {
		t.Fatalf("err = %v", err)
	}
	if len(*sent) != 3 {
		t.Errorf("sent %d requests, want 3", len(*sent))
	}
}

func TestRunPackageCommand_TheKeyIsGivenOnlyWhenTheRunAsksForIt(t *testing.T) {
	client, sent := runAPI(t, pending(`{"kind":"api_key"}`), `{"status":"done","result":{}}`)
	client.ApiKey = "the-key"

	if _, err := client.RunPackageCommand(context.Background(), PACKAGE_CONFIGURE_PATH, nil); err != nil {
		t.Fatalf("run: %v", err)
	}
	if _, first := (*sent)[0]["api_key"]; first {
		t.Errorf("the key was sent before the run asked for it")
	}
	if (*sent)[1]["api_key"] != "the-key" {
		t.Errorf("second request carries api_key %v", (*sent)[1]["api_key"])
	}
}

func TestRunPackageCommand_AKeyTheProviderDoesNotHaveIsAnError(t *testing.T) {
	client, _ := runAPI(t, pending(`{"kind":"api_key"}`))

	if _, err := client.RunPackageCommand(context.Background(), PACKAGE_CONFIGURE_PATH, nil); err == nil || err.Error() != errPackageRunNeedsKey {
		t.Fatalf("err = %v", err)
	}
}

func TestRunPackageCommand_AKeyAskedForTwiceIsAnError(t *testing.T) {
	client, _ := runAPI(t, pending(`{"kind":"api_key"}`))
	client.ApiKey = "the-key"

	if _, err := client.RunPackageCommand(context.Background(), PACKAGE_CONFIGURE_PATH, nil); err == nil || !strings.Contains(err.Error(), "asked for the key again") {
		t.Fatalf("err = %v", err)
	}
}

// answered is what the provider told the run about the work of the call before.
func answered(t *testing.T, sent *[]map[string]any, call int) map[string]any {
	t.Helper()
	if len(*sent) <= call {
		t.Fatalf("only %d requests were sent", len(*sent))
	}
	carried, _ := (*sent)[call]["run"].(map[string]any)
	answer, _ := carried["answer"].(map[string]any)
	return answer
}

// Work the provider does not do is told to the run, so the run ends as it
// must, with what it already did recorded.
func TestRunPackageCommand_WorkTheProviderDoesNotDoIsToldToTheRun(t *testing.T) {
	client, sent := runAPI(t, pending(`{"kind":"image","slug":"flags"}`), `{"status":"failed","error":"image: no"}`)

	if _, err := client.RunPackageCommand(context.Background(), PACKAGE_INSTALL_PATH, nil); err == nil || err.Error() != "image: no" {
		t.Fatalf("err = %v", err)
	}
	answer := answered(t, sent, 1)
	if answer["kind"] != "image" || !strings.Contains(answer["error"].(string), `asked the machine Terraform runs on for "image"`) {
		t.Errorf("answer = %v", answer)
	}
}

func TestRunPackageCommand_ASourceThatCannotBeHadIsToldToTheRun(t *testing.T) {
	url, commit := packageSource(t, map[string]string{})
	cases := map[string]string{
		`{"kind":"runner","runner":"rev-1","source":null}`:                                                                                      "the package's own directory",
		`{"kind":"runner","runner":"rev-1","source":{"url":"","reference":"abc","path":""}}`:                                                    "is not a repository at a commit",
		`{"kind":"runner","runner":"rev-1","source":{"url":"` + url + `","reference":"--upload-pack=x"}}`:                                       "is not a repository at a commit",
		`{"kind":"runner","runner":"rev-1","source":{"url":"` + url + `","reference":"0000000000000000000000000000000000000000","path":"pkg"}}`: "could not be fetched",
		`{"kind":"runner","runner":"rev-1","source":{"url":"` + url + `","reference":"` + commit + `","path":"missing"}}`:                       "has no directory missing",
	}
	for work, want := range cases {
		client, sent := runAPI(t, pending(work), `{"status":"failed","error":"stopped"}`)
		_, _ = client.RunPackageCommand(context.Background(), PACKAGE_INSTALL_PATH, nil)
		if answer := answered(t, sent, 1); answer["kind"] != "runner" || !strings.Contains(answer["error"].(string), want) {
			t.Errorf("%s: answer = %v, want an error with %q", work, answer, want)
		}
	}
}

func TestRunPackageCommand_AMachineWithoutGitSaysSo(t *testing.T) {
	url, commit := packageSource(t, map[string]string{})
	withoutOnPath(t, "git")
	client, sent := runAPI(t, pending(`{"kind":"runner","runner":"rev-1","source":{"url":"`+url+`","reference":"`+commit+`","path":"pkg"}}`), `{"status":"failed","error":"stopped"}`)

	_, _ = client.RunPackageCommand(context.Background(), PACKAGE_INSTALL_PATH, nil)
	reason, _ := answered(t, sent, 1)["error"].(string)
	if !strings.Contains(reason, "git is not on the PATH") || !strings.Contains(reason, "Set `no_hooks`") {
		t.Errorf("reason = %q", reason)
	}
}

func TestRunPackageCommand_ASourceDirectoryThatCannotBeMadeIsToldToTheRun(t *testing.T) {
	url, commit := packageSource(t, map[string]string{})
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
	client, sent := runAPI(t, pending(`{"kind":"runner","runner":"rev-1","source":{"url":"`+url+`","reference":"`+commit+`","path":"pkg"}}`), `{"status":"failed","error":"stopped"}`)

	_, _ = client.RunPackageCommand(context.Background(), PACKAGE_INSTALL_PATH, nil)
	if reason, _ := answered(t, sent, 1)["error"].(string); !strings.Contains(reason, "no such file or directory") {
		t.Errorf("reason = %q", reason)
	}
}

// runner and task are the two steps of a hook: the source the version pins is
// fetched once, then each task runs in the package's directory there.
func hookRun(t *testing.T, url, commit string, tasks ...string) []string {
	t.Helper()
	answers := []string{pending(`{"kind":"runner","runner":"rev-1","source":{"url":"` + url + `","reference":"` + commit + `","path":"pkg"}}`)}
	for _, task := range tasks {
		answers = append(answers, pending(task))
	}
	return append(answers, `{"status":"done","result":{}}`)
}

func TestRunPackageCommand_ATaskRunsInThePackagesSourceAndItsAnswerGoesBack(t *testing.T) {
	seen := filepath.Join(t.TempDir(), "seen")
	url, commit := packageSource(t, map[string]string{
		"bucket": `printf '%s|%s|%s|%s|%s|%s\n' "$NP_HOOK_CONTEXT" "$NP_API_KEY" "$NP_TOKEN" "$NP_API_URL" "$(basename "$PWD")" "$MISE_TRUSTED_CONFIG_PATHS" > "` + seen + `"
[ -f "$NP_SOURCE/tasks/bucket" ] || exit 3
echo "# what the task made" >> "$NP_OUTPUT"
echo "id=acme-state" >> "$NP_OUTPUT"
echo "created=true" >> "$NP_OUTPUT"
echo "region=us-east-1" >> "$NP_OUTPUT"
`,
		"second": `printf '{"id": 12345678901234567890, "created": false, "outputs": {"count": 2}}' > "$NP_OUTPUT"`,
	})
	stubMise(t)
	t.Setenv("MISE_TRUSTED_CONFIG_PATHS", "/already/trusted")
	client, sent := runAPI(t, hookRun(t, url, commit,
		`{"kind":"task","runner":"rev-1","task":"bucket","env":{"NP_HOOK_CONTEXT":"{\"action\":\"apply\"}"}}`,
		`{"kind":"runner","runner":"rev-1","source":{"url":"nowhere","reference":"x"}}`,
		`{"kind":"task","runner":"rev-1","task":"second","env":{}}`,
	)...)
	client.ApiKey = "the-key"

	if _, err := client.RunPackageCommand(context.Background(), PACKAGE_CONFIGURE_PATH, nil); err != nil {
		t.Fatalf("run: %v", err)
	}
	if answer := answered(t, sent, 1); answer["kind"] != "runner" || answer["error"] != nil {
		t.Errorf("the runner answered %v", answer)
	}
	first, _ := answered(t, sent, 2)["value"].(map[string]any)
	outputs, _ := first["outputs"].(map[string]any)
	if first["id"] != "acme-state" || first["created"] != true || len(outputs) != 1 || outputs["region"] != "us-east-1" {
		t.Errorf("the task answered %v", first)
	}
	// A source already readied is not fetched again: this one could not be.
	if answer := answered(t, sent, 3); answer["error"] != nil {
		t.Errorf("readying the same source again answered %v", answer)
	}
	second, _ := answered(t, sent, 4)["value"].(map[string]any)
	if second["id"] != "12345678901234567890" || second["created"] != false {
		t.Errorf("the task that answered JSON said %v", second)
	}

	raw, err := os.ReadFile(seen)
	if err != nil {
		t.Fatalf("the task did not run: %v", err)
	}
	told := strings.Split(strings.TrimSpace(string(raw)), "|")
	if told[0] != `{"action":"apply"}` || told[1] != "the-key" || told[2] != "test-token" || told[3] != "https://"+client.ApiURL || told[4] != "pkg" {
		t.Errorf("the task was told %q", told)
	}
	trusted := filepath.SplitList(told[5])
	if len(trusted) != 2 || trusted[0] != "/already/trusted" || !strings.HasSuffix(trusted[1], "source") {
		t.Errorf("mise was told to trust %q, want what was trusted and the fetched source", trusted)
	}
	if _, err := os.Stat(filepath.Dir(trusted[1])); !os.IsNotExist(err) {
		t.Errorf("the fetched source %s is still there after the run", trusted[1])
	}
}

func TestRunPackageCommand_AFailedTaskAnswersItsOwnLastLine(t *testing.T) {
	url, commit := packageSource(t, map[string]string{
		"loud":   "echo working\necho 'the bucket acme-state is not ours' >&2\necho 'mise ERROR task failed'\necho '[loud] ERROR exit 1'\nexit 1\n",
		"silent": "exit 4\n",
		"long":   "printf 'x%.0s' $(seq 1 600)\nexit 1\n",
		"object": "echo '{\"id\": ' > \"$NP_OUTPUT\"\n",
		"line":   "echo 'no equals sign' > \"$NP_OUTPUT\"\n",
	})
	stubMise(t)
	client, sent := runAPI(t, hookRun(t, url, commit,
		`{"kind":"task","runner":"rev-1","task":"loud"}`,
		`{"kind":"task","runner":"rev-1","task":"silent"}`,
		`{"kind":"task","runner":"rev-1","task":"long"}`,
		`{"kind":"task","runner":"rev-1","task":"object"}`,
		`{"kind":"task","runner":"rev-1","task":"line"}`,
		`{"kind":"task","runner":"rev-9","task":"loud"}`,
		`{"kind":"task","runner":"rev-1","task":"--version"}`,
		`{"kind":"task","runner":"rev-1"}`,
	)...)

	if _, err := client.RunPackageCommand(context.Background(), PACKAGE_INSTALL_PATH, nil); err != nil {
		t.Fatalf("run: %v", err)
	}
	wants := []string{
		"the bucket acme-state is not ours",
		"the task silent failed: exit status 4",
		strings.Repeat("x", 512),
		"starts as JSON and is not",
		"an answer is one `key=value` a line, or one JSON object",
		`a task of "rev-9", whose source it never asked to ready`,
		`"--version" is not the name of a task`,
		`"" is not the name of a task`,
	}
	for index, want := range wants {
		reason, _ := answered(t, sent, index+2)["error"].(string)
		if !strings.Contains(reason, want) || (index == 2 && reason != want) {
			t.Errorf("task %d answered %q, want %q", index, reason, want)
		}
	}
}

func TestRunPackageCommand_AMachineWithoutMiseSaysSo(t *testing.T) {
	url, commit := packageSource(t, map[string]string{"bucket": "exit 0\n"})
	withoutOnPath(t, "mise")
	client, sent := runAPI(t, hookRun(t, url, commit, `{"kind":"task","runner":"rev-1","task":"bucket"}`)...)

	if _, err := client.RunPackageCommand(context.Background(), PACKAGE_INSTALL_PATH, nil); err != nil {
		t.Fatalf("run: %v", err)
	}
	reason, _ := answered(t, sent, 2)["error"].(string)
	if !strings.Contains(reason, "mise is not on the PATH of the machine that runs Terraform") || !strings.Contains(reason, "`no_hooks`") {
		t.Errorf("reason = %q", reason)
	}
}

// A task that removes the file it answers in said nothing: its id is the
// platform's to choose.
func TestRunPackageCommand_ATaskThatSaysNothingAnswersNothing(t *testing.T) {
	url, commit := packageSource(t, map[string]string{"quiet": "rm -f \"$NP_OUTPUT\"\n"})
	stubMise(t)
	client, sent := runAPI(t, hookRun(t, url, commit, `{"kind":"task","runner":"rev-1","task":"quiet"}`)...)

	if _, err := client.RunPackageCommand(context.Background(), PACKAGE_INSTALL_PATH, nil); err != nil {
		t.Fatalf("run: %v", err)
	}
	value, _ := answered(t, sent, 2)["value"].(map[string]any)
	if outputs, _ := value["outputs"].(map[string]any); value["id"] != "" || value["created"] != false || len(outputs) != 0 {
		t.Errorf("the quiet task answered %v", value)
	}
}

func TestPackageRevision_KeepsManifestOnlyWhenItHoldsOne(t *testing.T) {
	cases := map[string]bool{
		`{"id":"rev-1"}`:                           false,
		`{"id":"rev-1","manifest":null}`:           false,
		`{"id":"rev-1","manifest":{"slug":"x"}}`:   true,
		`{"id":"rev-1","manifest": {"hooks":{}} }`: true,
	}
	for raw, want := range cases {
		revision := &PackageRevision{}
		if err := json.Unmarshal([]byte(raw), revision); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if got := revision.KeepsManifest(); got != want {
			t.Errorf("%s keeps a manifest = %v, want %v", raw, got, want)
		}
	}
}

// The run's reason is the task's last line. What the task wrote before it is
// only on this machine, so it follows the reason in the error.
func TestRunPackageCommand_AFailedRunCarriesWhatItsTaskWrote(t *testing.T) {
	url, commit := packageSource(t, map[string]string{
		"deploy": "echo 'applying 3 manifests'\necho 'deployment/api rolled out'\necho 'the ingress was refused: no class nginx' >&2\nexit 1\n",
		"quick":  "echo 'no credentials' >&2\nexit 1\n",
	})
	stubMise(t)
	client, _ := runAPI(t, append(hookRun(t, url, commit, `{"kind":"task","runner":"rev-1","task":"deploy"}`)[:2],
		`{"status":"failed","error":"after_configure, task deploy: the ingress was refused: no class nginx"}`)...)

	_, err := client.RunPackageCommand(context.Background(), PACKAGE_CONFIGURE_PATH, nil)
	want := "after_configure, task deploy: the ingress was refused: no class nginx\n\nWhat the task deploy wrote:\napplying 3 manifests\ndeployment/api rolled out\nthe ingress was refused: no class nginx"
	if err == nil || err.Error() != want {
		t.Fatalf("err = %q, want %q", err, want)
	}

	// One line is the reason itself: it is not said twice.
	client, _ = runAPI(t, append(hookRun(t, url, commit, `{"kind":"task","runner":"rev-1","task":"quick"}`)[:2],
		`{"status":"failed","error":"before_install, task quick: no credentials"}`)...)
	if _, err := client.RunPackageCommand(context.Background(), PACKAGE_INSTALL_PATH, nil); err == nil || err.Error() != "before_install, task quick: no credentials" {
		t.Fatalf("err = %q", err)
	}
}

// A task that writes without end is cut to its last part.
func TestRunPackageCommand_WhatALongTaskWroteIsCutToItsEnd(t *testing.T) {
	url, commit := packageSource(t, map[string]string{"chatty": "i=0\nwhile [ $i -lt 400 ]; do echo \"line $i of the build log\"; i=$((i+1)); done\necho 'the build failed' >&2\nexit 1\n"})
	stubMise(t)
	client, _ := runAPI(t, append(hookRun(t, url, commit, `{"kind":"task","runner":"rev-1","task":"chatty"}`)[:2], `{"status":"failed","error":"after_install, task chatty: the build failed"}`)...)

	_, err := client.RunPackageCommand(context.Background(), PACKAGE_INSTALL_PATH, nil)
	if err == nil || !strings.HasSuffix(err.Error(), "line 399 of the build log\nthe build failed") || strings.Contains(err.Error(), "line 0 of") || len(err.Error()) > 4300 {
		t.Fatalf("err has %d bytes and ends %q", len(err.Error()), err.Error()[len(err.Error())-60:])
	}
}
