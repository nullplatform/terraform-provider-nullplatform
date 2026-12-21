package fakeplatform

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
)

// PackageRunRevision is one version of the package: its semver, and whether it
// keeps a manifest. A version that keeps none is installed by its installation
// alone, and has nothing to configure.
type PackageRunRevision struct {
	Version  string
	Manifest bool
}

// PackageRunStep is one thing the manifest brings on a command, in the order
// the platform does them: a component it creates itself (ResourceType), a task
// of a hook the caller's machine runs (When, the hook: before_install,
// after_configure, ...), or work handed to the caller as it is (Work).
type PackageRunStep struct {
	Name         string
	ResourceType string
	When         string
	Work         Item
}

// PackageRunContract is the package one test installs and configures, and what
// the API's run routes (main-service-api docs/PACKAGE-RUNS.md) do with it.
// Fields may change between steps: the routes read them at request time.
type PackageRunContract struct {
	ID   string
	Slug string
	// Revisions is the package's versions by revision id.
	Revisions         map[string]PackageRunRevision
	DefaultRevisionID string
	// Source is what a version with hooks pins as its source: the repository,
	// the commit and the package's path in it.
	Source Item
	// Install and Configure are what the manifest brings on each command.
	Install   []PackageRunStep
	Configure []PackageRunStep
	// NeedsKey is a manifest that carries ${api_key}: the run asks for the key.
	NeedsKey bool
	// HandsBack is a run that outlasts one request: every command hands itself
	// back once (`continue`) before it goes on.
	HandsBack bool
	// Namesakes are other packages of the same slug visible wherever this one
	// is, by id: a slug then names no single package.
	Namesakes []string
	// Unreadable refuses every read of the package and its versions (403), as
	// for a caller that may install it and not read it.
	Unreadable bool
	// Keys is the api_key each run request carried, in order ("" for none).
	Keys []string
}

func (c *PackageRunContract) revisionByVersion(version string) (string, bool) {
	if version == "" {
		return c.DefaultRevisionID, c.DefaultRevisionID != ""
	}
	for id, revision := range c.Revisions {
		if revision.Version == version {
			return id, true
		}
	}
	return "", false
}

func (c *PackageRunContract) answer() Item {
	return Item{
		"id": c.ID, "slug": c.Slug, "name": c.Slug, "nrn": "organization=1",
		"default_revision_id": c.DefaultRevisionID, "latest_revision_id": c.DefaultRevisionID,
	}
}

// packageRun is the journal of one run, as the caller carries it between two
// calls: what the run already did, with what each thing answered.
type packageRun struct {
	journal []Item
	answer  Item
	work    Item
}

// local is work for the caller. A step in the journal answers what it answered
// before; the first that is not takes the answer the request carries, or stops
// the run with the work.
func (r *packageRun) local(label string, work Item) (value any, failure string, done bool) {
	for _, entry := range r.journal {
		if entry["step"] == label {
			failure, _ = entry["error"].(string)
			return entry["value"], failure, true
		}
	}
	if r.answer != nil {
		entry := Item{"step": label, "value": r.answer["value"]}
		if failure, _ = r.answer["error"].(string); failure != "" {
			entry["error"] = failure
		}
		r.journal = append(r.journal, entry)
		r.answer = nil
		return entry["value"], failure, true
	}
	r.work = work
	return nil, "", false
}

// read is what the run found the first time it looked: a later call answers
// the same, whatever the run itself wrote since.
func (r *packageRun) read(label string, find func() any) any {
	for _, entry := range r.journal {
		if entry["step"] == label {
			return entry["value"]
		}
	}
	value := find()
	r.journal = append(r.journal, Item{"step": label, "value": value})
	return value
}

// handedBack is a run that goes on in a new request: the first call stops, and
// the next finds the step in its journal.
func (r *packageRun) handedBack() bool {
	for _, entry := range r.journal {
		if entry["step"] == "continue" {
			return true
		}
	}
	r.journal = append(r.journal, Item{"step": "continue"})
	r.work = Item{"kind": "continue"}
	return false
}

// sealed is the journal as it is handed out: its last entry says how many it
// holds, and one that comes back otherwise is not this run's.
func (r *packageRun) sealed() []Item {
	return append(append([]Item{}, r.journal...), Item{"seal": len(r.journal)})
}

func openedPackageRun(body Item) (*packageRun, bool) {
	run := &packageRun{}
	carried, _ := body["run"].(map[string]any)
	if carried == nil {
		return run, true
	}
	entries, _ := carried["journal"].([]any)
	for _, raw := range entries {
		entry, _ := raw.(map[string]any)
		run.journal = append(run.journal, entry)
	}
	last := len(run.journal) - 1
	if last < 0 || run.journal[last]["seal"] != float64(last) {
		return nil, false
	}
	run.journal = run.journal[:last]
	run.answer, _ = carried["answer"].(map[string]any)
	return run, true
}

// packageRunCommand is one command: it answers what it did, or why it stopped.
// It is run again from its first line on every call, and stops by leaving work
// on the run.
type packageRunCommand func(s *Server, run *packageRun, body Item) (result Item, failure string)

// answerPackageRun carries a command for one request: done, failed, or pending
// with the work and the journal.
func (c *PackageRunContract) answerPackageRun(s *Server, raw []byte, command packageRunCommand) *Answer {
	body := Item{}
	_ = json.Unmarshal(raw, &body)
	key, _ := body["api_key"].(string)
	c.Keys = append(c.Keys, key)

	run, ok := openedPackageRun(body)
	if !ok {
		return &Answer{Status: http.StatusConflict, Body: Item{"message": "this run cannot be continued: its journal is not the one the last answer handed out. Run the command again"}}
	}
	if c.HandsBack && !run.handedBack() {
		return &Answer{Status: http.StatusOK, Body: Item{"status": "pending", "work": run.work, "run": Item{"journal": run.sealed()}}}
	}
	result, failure := command(s, run, body)
	switch {
	case run.work != nil:
		return &Answer{Status: http.StatusOK, Body: Item{"status": "pending", "work": run.work, "run": Item{"journal": run.sealed()}}}
	case failure != "":
		answer := Item{"status": "failed", "error": failure}
		if result != nil {
			answer["result"] = result
		}
		return &Answer{Status: http.StatusOK, Body: answer}
	}
	return &Answer{Status: http.StatusOK, Body: Item{"status": "done", "result": result}}
}

// visible finds the package by the slug a run is asked with.
func (c *PackageRunContract) visible(nrn, slug string) string {
	if slug != c.Slug {
		return fmt.Sprintf("expected exactly one package %q visible at %s, got 0: publish it at that NRN or an ancestor first", slug, nrn)
	}
	if len(c.Namesakes) > 0 {
		return fmt.Sprintf("%d packages named %q are visible at %s, published at organization=1; organization=1:account=2: a slug names one package at a place, so unpublish the ones that should not be there (`np package unpublish %s --nrn <where it is published>`)", len(c.Namesakes)+1, slug, nrn, slug)
	}
	return ""
}

// installationAt is the package's installation at exactly the nrn.
func (c *PackageRunContract) installationAt(s *Server, nrn string) Item {
	for _, item := range s.collections["package_installations"].items {
		if item["nrn"] == nrn && item["package_id"] == c.ID {
			return item
		}
	}
	return nil
}

// installationCovering is the installation that governs a place: the one of
// the package at the nrn or above it, the nearest first.
func (c *PackageRunContract) installationCovering(s *Server, nrn string) Item {
	var nearest Item
	for _, item := range s.collections["package_installations"].items {
		at := Str(item, "nrn")
		if item["package_id"] != c.ID || (nrn != at && !strings.HasPrefix(nrn, at+":")) {
			continue
		}
		if nearest == nil || len(at) > len(Str(nearest, "nrn")) {
			nearest = item
		}
	}
	return nearest
}

// placeLabel words a place the way the API does.
func placeLabel(configuration Item) string {
	dimensions, _ := configuration["dimensions"].(map[string]any)
	keys := make([]string, 0, len(dimensions))
	for key := range dimensions {
		keys = append(keys, fmt.Sprintf("%s=%v", key, dimensions[key]))
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		return Str(configuration, "nrn")
	}
	return fmt.Sprintf("%s [%s]", Str(configuration, "nrn"), strings.Join(keys, ", "))
}

func samePlace(configuration Item, nrn string, dimensions map[string]any) bool {
	theirs, _ := configuration["dimensions"].(map[string]any)
	if configuration["nrn"] != nrn || len(theirs) != len(dimensions) {
		return false
	}
	for key, value := range dimensions {
		if fmt.Sprint(theirs[key]) != fmt.Sprint(value) {
			return false
		}
	}
	return true
}

// placed runs the steps of a command: the components are recorded as created
// (or imported, when the request gives their id), the tasks are handed to the
// caller. It answers what is recorded, what the tasks answered, and why it
// stopped. A stop for work leaves it on the run.
func (c *PackageRunContract) placed(run *packageRun, steps []PackageRunStep, body Item, context Item, previous []any, version string) (resources []any, outputs Item, failure string) {
	imports, _ := body["imports"].(map[string]any)
	outputs = Item{}
	known := map[string]Item{}
	for _, raw := range previous {
		if recorded, ok := raw.(map[string]any); ok {
			known[Str(recorded, "resource_type")+"/"+Str(recorded, "name")] = recorded
		}
	}
	for index, step := range steps {
		if step.Work != nil {
			if _, failure, done := run.local(fmt.Sprintf("work %d", index), step.Work); !done || failure != "" {
				return resources, outputs, failure
			}
			continue
		}
		if step.When == "" {
			ref := step.ResourceType + "/" + step.Name
			recorded := Item{"name": step.Name, "resource_type": step.ResourceType, "ref": ref, "version": version}
			switch {
			case imports[step.Name] != nil:
				recorded["id"], recorded["origin"] = imports[step.Name], "imported"
			case known[ref] != nil:
				recorded["id"], recorded["origin"] = known[ref]["id"], known[ref]["origin"]
			default:
				recorded["id"], recorded["origin"] = fmt.Sprintf("%s-of-%s", step.Name, strings.ReplaceAll(Str(context, "nrn"), "=", "-")), "created"
			}
			resources = append(resources, recorded)
			continue
		}
		if body["no_hooks"] == true {
			if before := known["hook/"+step.Name]; before != nil {
				resources = append(resources, before)
			}
			continue
		}
		id := ""
		if before := known["hook/"+step.Name]; before != nil {
			id = Str(before, "id")
		}
		told := Item{}
		for key, value := range context {
			told[key] = value
		}
		told["action"], told["hook"], told["task"], told["id"] = "apply", step.When, step.Name, id
		encoded, _ := json.Marshal(told)
		value, failure, done := run.local("task apply hook/"+step.Name, Item{
			"kind": "task", "runner": context["revision"], "task": step.Name,
			"env": Item{"NP_HOOK_CONTEXT": string(encoded)},
		})
		if !done {
			return resources, outputs, ""
		}
		if failure != "" {
			// What an earlier run made and this one did not reach stays recorded.
			for _, later := range steps[index:] {
				if before := known[stepRef(later)]; before != nil {
					resources = append(resources, before)
				}
			}
			return resources, outputs, fmt.Sprintf("%s, task %s: %s", step.When, step.Name, failure)
		}
		said, _ := value.(map[string]any)
		if answered, _ := said["id"].(string); answered != "" {
			id = answered
		}
		if id == "" {
			id = step.Name
		}
		noted, _ := said["outputs"].(map[string]any)
		names := make([]any, 0, len(noted))
		for key, value := range noted {
			outputs[key] = value
			names = append(names, key)
		}
		resources = append(resources, Item{
			"name": step.Name, "resource_type": "hook", "ref": "hook/" + step.Name, "id": id,
			"origin": "created", "version": version, "outputs": names,
		})
	}
	return resources, outputs, ""
}

// removed tells the tasks of what a command made to remove theirs, the last
// made first. It answers what is left when one could not.
func (c *PackageRunContract) removed(run *packageRun, resources []any, body Item, context Item) (left []any, failure string) {
	for index := len(resources) - 1; index >= 0; index-- {
		recorded, _ := resources[index].(map[string]any)
		if recorded["resource_type"] != "hook" || body["no_hooks"] == true {
			continue
		}
		told := Item{}
		for key, value := range context {
			told[key] = value
		}
		told["action"], told["task"], told["id"] = "remove", recorded["name"], recorded["id"]
		encoded, _ := json.Marshal(told)
		_, failure, done := run.local(fmt.Sprintf("task remove hook/%v %s", recorded["name"], Str(context, "nrn")), Item{
			"kind": "task", "runner": context["revision"], "task": recorded["name"],
			"env": Item{"NP_HOOK_CONTEXT": string(encoded)},
		})
		if !done {
			return nil, ""
		}
		if failure != "" {
			return resources[:index+1], fmt.Sprintf("task %v: %s", recorded["name"], failure)
		}
	}
	return nil, ""
}

// ready asks the caller for the key a manifest carries and for the source its
// tasks run in, when the command has tasks to run. False: the run stopped.
func (c *PackageRunContract) ready(run *packageRun, body Item, revisionID string, tasks bool) bool {
	if key, _ := body["api_key"].(string); c.NeedsKey && key == "" {
		run.work = Item{"kind": "api_key"}
		return false
	}
	if !tasks || body["no_hooks"] == true {
		return true
	}
	_, _, done := run.local("runner "+revisionID, Item{"kind": "runner", "runner": revisionID, "source": c.Source})
	return done
}

// stepRef is the name a step is recorded by.
func stepRef(step PackageRunStep) string {
	if step.When != "" {
		return "hook/" + step.Name
	}
	return step.ResourceType + "/" + step.Name
}

func hasTasks(steps []PackageRunStep) bool {
	for _, step := range steps {
		if step.When != "" {
			return true
		}
	}
	return false
}

func hasHooks(resources []any) bool {
	for _, raw := range resources {
		if recorded, _ := raw.(map[string]any); recorded["resource_type"] == "hook" {
			return true
		}
	}
	return false
}

func (c *PackageRunContract) install(s *Server, run *packageRun, body Item) (Item, string) {
	nrn, slug := Str(body, "nrn"), Str(body, "slug")
	if refusal := c.visible(nrn, slug); refusal != "" {
		return nil, refusal
	}
	revisionID, found := c.revisionByVersion(Str(body, "version"))
	if !found {
		return nil, fmt.Sprintf("%s has no revision %s", slug, Str(body, "version"))
	}
	revision := c.Revisions[revisionID]
	out := Item{"nrn": nrn, "package": slug, "package_id": c.ID, "version": revision.Version, "package_revision_id": revisionID}
	if revision.Manifest && !c.ready(run, body, revisionID, hasTasks(c.Install)) {
		return nil, ""
	}

	installations := s.collections["package_installations"]
	current := c.installationAt(s, nrn)
	// What was there when the run started, as every call of it sees it.
	before, _ := run.read("installation at "+nrn, func() any {
		if current == nil {
			return nil
		}
		return Item{"version": current["default_version"], "resources": current["resources"]}
	}).(map[string]any)
	previousVersion := Str(before, "version")
	previous, _ := before["resources"].([]any)
	switch {
	case current == nil:
		current = Item{"nrn": nrn, "package_id": c.ID, "default_revision_id": revisionID, "default_version": revision.Version, "visible_to": []any{nrn}, "created_by": "3", "status": "active"}
		if meta, given := body["meta"]; given {
			current["meta"] = meta
		}
		if revision.Manifest {
			current["status"] = "pending"
		}
		installations.store(current)
		out["action"] = "created"
	default:
		out["action"] = "unchanged"
		if current["default_revision_id"] != revisionID {
			current["default_revision_id"], current["default_version"] = revisionID, revision.Version
			out["action"] = "updated"
		}
		if meta, given := body["meta"]; given {
			current["meta"] = meta
		}
	}
	out["installation_id"] = current["id"]
	if !revision.Manifest {
		return out, ""
	}

	context := Item{
		"nrn": nrn, "dimensions": Item{}, "values": Item{}, "revision": revisionID,
		"installation_id": current["id"],
		"package":         Item{"slug": slug, "version": revision.Version, "previous_version": previousVersion},
	}
	resources, outputs, failure := c.placed(run, c.Install, body, context, previous, revision.Version)
	if run.work != nil {
		return nil, ""
	}
	current["resources"], current["message"], current["status"] = resources, nil, "active"
	if len(outputs) > 0 {
		current["outputs"] = outputs
		out["outputs"] = outputs
	}
	if failure != "" {
		current["status"], current["message"] = "failed", failure
	}
	out["status"], out["recorded"], out["components"] = current["status"], true, resources
	return out, failure
}

func (c *PackageRunContract) uninstall(s *Server, run *packageRun, body Item) (Item, string) {
	nrn, slug := Str(body, "nrn"), Str(body, "slug")
	if refusal := c.visible(nrn, slug); refusal != "" {
		return nil, refusal
	}
	out := Item{"nrn": nrn, "package": slug}
	installation := c.installationAt(s, nrn)
	if installation == nil {
		out["installed"] = false
		return out, ""
	}
	out["installation_id"] = installation["id"]
	var places []string
	for _, configuration := range s.collections["package_configurations"].items {
		if configuration["installation_id"] == installation["id"] {
			places = append(places, placeLabel(configuration))
		}
	}
	if len(places) > 0 && body["all"] != true {
		sort.Strings(places)
		return nil, fmt.Sprintf("%s is configured for %d place(s) there (%s): remove each with `np package unconfigure`, or pass --all", slug, len(places), strings.Join(places, "; "))
	}
	revisionID := Str(installation, "default_revision_id")
	resources, _ := installation["resources"].([]any)
	if !c.ready(run, body, revisionID, hasHooks(resources)) {
		return nil, ""
	}
	context := Item{
		"nrn": nrn, "dimensions": Item{}, "values": Item{}, "revision": revisionID,
		"installation_id": installation["id"],
		"package":         Item{"slug": slug, "version": installation["default_version"], "previous_version": ""},
	}
	left, failure := c.removed(run, resources, body, context)
	if run.work != nil {
		return nil, ""
	}
	delete(s.collections["package_installations"].items, Str(installation, "id"))
	s.Deletes++
	out["action"] = "deleted"
	if failure != "" {
		out["left"] = ofTheInstallation(left)
		return out, fmt.Sprintf("the installation is deleted, and not everything it created could be removed: %s. What is still there is listed under `left`, with its id", failure)
	}
	return out, ""
}

func ofTheInstallation(left []any) []any {
	out := make([]any, 0, len(left))
	for _, raw := range left {
		recorded, _ := raw.(map[string]any)
		out = append(out, Item{
			"of": "the installation", "name": recorded["name"], "resource_type": recorded["resource_type"],
			"id": recorded["id"], "origin": recorded["origin"],
		})
	}
	return out
}

func (c *PackageRunContract) configure(s *Server, run *packageRun, body Item) (Item, string) {
	nrn, slug := Str(body, "nrn"), Str(body, "slug")
	if refusal := c.visible(nrn, slug); refusal != "" {
		return nil, refusal
	}
	installation := c.installationCovering(s, nrn)
	if installation == nil {
		return nil, fmt.Sprintf("%s is not installed at %s or above: run `np package install %s` first, with --nrn to install it below your organization", slug, nrn, slug)
	}
	revisionID := Str(installation, "default_revision_id")
	revision := c.Revisions[revisionID]
	if !revision.Manifest {
		return nil, fmt.Sprintf("version %s of %s keeps no manifest, and --dir is not that package: run configure from the package's directory, or pass --dir", revision.Version, slug)
	}
	dimensions, _ := body["dimensions"].(map[string]any)
	if dimensions == nil {
		dimensions = map[string]any{}
	}
	values, _ := body["values"].(map[string]any)
	out := Item{"nrn": nrn, "package": slug, "version": revision.Version, "installation_id": installation["id"], "dimensions": dimensions}
	if !c.ready(run, body, revisionID, hasTasks(c.Configure)) {
		return nil, ""
	}

	configurations := s.collections["package_configurations"]
	var place Item
	for _, configuration := range configurations.items {
		if configuration["package_id"] == c.ID && samePlace(configuration, nrn, dimensions) {
			place = configuration
		}
	}
	before, _ := run.read("place at "+nrn, func() any {
		if place == nil {
			return nil
		}
		return Item{"version": place["version"], "resources": place["resources"]}
	}).(map[string]any)
	previousVersion := Str(before, "version")
	previous, _ := before["resources"].([]any)
	context := Item{
		"nrn": nrn, "dimensions": dimensions, "values": values, "revision": revisionID,
		"installation_id": installation["id"],
		"package":         Item{"slug": slug, "version": revision.Version, "previous_version": previousVersion},
	}
	resources, outputs, failure := c.placed(run, c.Configure, body, context, previous, revision.Version)
	if run.work != nil {
		return nil, ""
	}
	if place == nil {
		place = Item{"package_id": c.ID, "nrn": nrn, "dimensions": dimensions, "created_by": "3"}
		configurations.store(place)
	}
	place["installation_id"], place["governing_installation_id"] = installation["id"], installation["id"]
	place["version"], place["resources"], place["values"] = revision.Version, resources, values
	place["status"], place["message"] = "active", nil
	if len(outputs) > 0 {
		place["outputs"] = outputs
		out["outputs"] = outputs
	}
	if failure != "" {
		place["status"], place["message"] = "failed", failure
	}
	out["status"], out["recorded"], out["components"], out["configuration_id"] = place["status"], true, resources, place["id"]
	return out, failure
}

func (c *PackageRunContract) unconfigure(s *Server, run *packageRun, body Item) (Item, string) {
	nrn, slug := Str(body, "nrn"), Str(body, "slug")
	if refusal := c.visible(nrn, slug); refusal != "" {
		return nil, refusal
	}
	dimensions, _ := body["dimensions"].(map[string]any)
	if dimensions == nil {
		dimensions = map[string]any{}
	}
	out := Item{"nrn": nrn, "package": slug, "dimensions": dimensions}
	installation := c.installationCovering(s, nrn)
	if installation == nil {
		out["installed"] = false
		return out, ""
	}
	out["installation_id"] = installation["id"]
	configurations := s.collections["package_configurations"]
	var place Item
	for _, configuration := range configurations.items {
		if configuration["package_id"] == c.ID && samePlace(configuration, nrn, dimensions) {
			place = configuration
		}
	}
	if place == nil {
		out["configured"] = false
		return out, ""
	}
	revisionID := Str(installation, "default_revision_id")
	resources, _ := place["resources"].([]any)
	if !c.ready(run, body, revisionID, hasHooks(resources)) {
		return nil, ""
	}
	context := Item{
		"nrn": nrn, "dimensions": dimensions, "values": Item{}, "revision": revisionID,
		"installation_id": installation["id"],
		"package":         Item{"slug": slug, "version": place["version"], "previous_version": ""},
	}
	left, failure := c.removed(run, resources, body, context)
	if run.work != nil {
		return nil, ""
	}
	if failure != "" {
		place["status"], place["message"], place["resources"] = "failed", failure, left
		out["status"] = "failed"
		return out, failure
	}
	delete(configurations.items, Str(place, "id"))
	s.Deletes++
	out["status"], out["recorded"] = "removed", true
	return out, ""
}

// RegisterPackageRuns mounts what installing and configuring a package by
// running its manifest touches: the package and its versions (/packages), its
// installations with the rules of RegisterPackageInstallation and the install
// and uninstall runs, and its configurations with the configure and
// unconfigure runs. Messages are the API's own.
func RegisterPackageRuns(s *Server, installations *PackageInstallationContract, pkg *PackageRunContract) {
	refused := &Answer{Status: http.StatusForbidden, Body: Item{"message": "Forbidden: missing package:read"}}
	s.Register("packages", "pkg", Hooks{
		OnRequest: func(s *Server, method string, segments []string, _ []byte) *Answer {
			if pkg.Unreadable {
				return refused
			}
			switch {
			case len(segments) == 0:
				results := []any{}
				if s.Query().Get("slug") == pkg.Slug {
					results = append(results, pkg.answer())
					for _, id := range pkg.Namesakes {
						namesake := pkg.answer()
						namesake["id"] = id
						results = append(results, namesake)
					}
				}
				return &Answer{Status: http.StatusOK, Body: Item{"results": results}}
			case segments[0] != pkg.ID:
				return &Answer{Status: http.StatusNotFound, Body: Item{"message": "Package not found"}}
			case len(segments) == 1:
				return &Answer{Status: http.StatusOK, Body: pkg.answer()}
			}
			revision, held := pkg.Revisions[segments[len(segments)-1]]
			if !held {
				return &Answer{Status: http.StatusNotFound, Body: Item{"message": "Package revision not found"}}
			}
			answer := Item{"id": segments[len(segments)-1], "package_id": pkg.ID, "version": revision.Version, "components": []any{}, "manifest": nil}
			if revision.Manifest {
				answer["manifest"] = Item{"name": pkg.Slug, "slug": pkg.Slug, "version": revision.Version, "components": []any{}}
			}
			return &Answer{Status: http.StatusOK, Body: answer}
		},
	})

	hooks := packageInstallationHooks(installations)
	hooks.OnRequest = func(s *Server, method string, segments []string, raw []byte) *Answer {
		if method != http.MethodPost || len(segments) != 1 {
			return nil
		}
		switch segments[0] {
		case "install":
			return pkg.answerPackageRun(s, raw, pkg.install)
		case "uninstall":
			return pkg.answerPackageRun(s, raw, pkg.uninstall)
		}
		return nil
	}
	s.RegisterWith("package_installations", "inst", Options{CreateStatus: http.StatusCreated}, hooks)

	s.Register("package_configurations", "conf", Hooks{
		OnRequest: func(s *Server, method string, segments []string, raw []byte) *Answer {
			if method != http.MethodPost || len(segments) != 1 {
				return nil
			}
			switch segments[0] {
			case "configure":
				return pkg.answerPackageRun(s, raw, pkg.configure)
			case "unconfigure":
				return pkg.answerPackageRun(s, raw, pkg.unconfigure)
			}
			return nil
		},
	})
}
