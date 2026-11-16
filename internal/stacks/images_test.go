package stacks

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/serialexp/sorry-portainer/internal/imagecheck"
	"github.com/serialexp/sorry-portainer/internal/podman"
	"github.com/serialexp/sorry-portainer/internal/protocol"
)

func digest(c string) string { return "sha256:" + strings.Repeat(c, 64) }

type fakeImages struct {
	mu      sync.Mutex
	local   []podman.LocalImage
	listErr error
	pulled  []string
	pullErr error
	// absent are the references ImageExists says Podman lacks; pullErrs
	// fail the pulls of particular references. A pull that works makes the
	// reference present.
	absent   map[string]bool
	pullErrs map[string]error
	// ids are the image IDs particular references pull as; others pull as
	// 0123456789ab.
	ids map[string]string
}

func (f *fakeImages) LocalImages(context.Context) ([]podman.LocalImage, error) {
	return f.local, f.listErr
}

func (f *fakeImages) ImageExists(_ context.Context, ref string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.absent[ref], nil
}

func (f *fakeImages) Pull(_ context.Context, ref string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pulled = append(f.pulled, ref)
	if err := f.pullErrs[ref]; err != nil {
		return "", err
	}
	if f.pullErr == nil {
		delete(f.absent, ref)
	}
	if id, ok := f.ids[ref]; ok {
		return id, f.pullErr
	}
	return "0123456789ab", f.pullErr
}

func (f *fakeImages) pulledSnapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.pulled...)
}

type fakeChecker struct {
	remotes   map[string]imagecheck.Remote
	asked     []string
	forced    bool
	built     []string
	forgotten []string
}

func (f *fakeChecker) Latest(_ context.Context, refs []string, force bool) map[string]imagecheck.Remote {
	f.asked = append(f.asked, refs...)
	f.forced = force
	out := map[string]imagecheck.Remote{}
	for _, ref := range refs {
		out[ref] = f.remotes[ref]
	}
	return out
}

func (f *fakeChecker) Built(_ context.Context, ref, digest string) (time.Time, error) {
	f.built = append(f.built, ref+"@"+digest)
	return time.Unix(1_790_000_000, 0), nil
}

func (f *fakeChecker) Forget(ref string) { f.forgotten = append(f.forgotten, ref) }

const imageStack = `services:
  app:
    image: docker.io/aeolun/homes
  worker:
    image: docker.io/aeolun/homes:latest
  db:
    image: mysql:8
  cache:
    image: redis:7
  pinned:
    image: quay.io/libpod/busybox@sha256:` + "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" + `
  built:
    build: .
  templated:
    image: ${APP_IMAGE}
  mirror:
    image: quay.io/team/mirror:1
`

func imageManager(t *testing.T, containers []podman.ProjectContainer) (*Manager, *fakeImages, *fakeChecker, *recordingExecutor) {
	t.Helper()
	executor := &recordingExecutor{}
	m := New(t.TempDir(), "agent", executor)
	if _, err := m.Save(context.Background(), "homes", imageStack, nil, nil); err != nil {
		t.Fatal(err)
	}
	m.EnableRuntimeStatus(&fakeLister{containers: map[string][]podman.ProjectContainer{m.project("homes"): containers}})
	images := &fakeImages{local: []podman.LocalImage{
		{ID: "old", Names: []string{"docker.io/aeolun/homes:previous"}, RepoDigests: []string{"docker.io/aeolun/homes@" + digest("a")}, Digest: digest("a")},
		// Pulled through a multi-platform tag: the index's digest and the platform's.
		{ID: "new", Names: []string{"docker.io/aeolun/homes:latest"}, RepoDigests: []string{"docker.io/aeolun/homes@" + digest("c"), "docker.io/aeolun/homes@" + digest("b")}, Digest: digest("b")},
		{ID: "mysql", Names: []string{"docker.io/library/mysql:8"}, RepoDigests: []string{"docker.io/library/mysql@" + digest("d")}, Digest: digest("d")},
	}}
	checker := &fakeChecker{remotes: map[string]imagecheck.Remote{
		"docker.io/aeolun/homes:latest": {Digest: digest("b"), CheckedAt: time.Unix(1_800_000_000, 0)},
		"mysql:8":                       {Digest: digest("d"), CheckedAt: time.Unix(1_800_000_000, 0)},
		"redis:7":                       {Digest: digest("e"), CheckedAt: time.Unix(1_800_000_000, 0)},
		"quay.io/team/mirror:1":         {Digest: digest("f"), CheckedAt: time.Unix(1_700_000_000, 0), Err: "dial tcp: i/o timeout", Failure: imagecheck.Unreachable},
	}}
	m.EnableImageChecks(images, checker)
	return m, images, checker, executor
}

func TestImagesComparesEachServiceWithItsTag(t *testing.T) {
	m, _, checker, _ := imageManager(t, []podman.ProjectContainer{
		// app runs the image the tag pointed to before the last push.
		{Name: "agent-homes_app_1", Service: "app", Image: "docker.io/aeolun/homes:latest", ImageID: "old", State: "running"},
		{Name: "agent-homes_worker_1", Service: "worker", Image: "docker.io/aeolun/homes:latest", ImageID: "new", State: "running"},
	})
	got, err := m.Images(context.Background(), "homes", true)
	if err != nil {
		t.Fatal(err)
	}
	checked := int64(1_800_000_000)
	want := []protocol.ServiceImage{
		{Service: "app", Image: "docker.io/aeolun/homes:latest", Status: protocol.ImageBehind, Registry: "docker.io",
			RunningDigest: digest("a"), LatestDigest: digest("b"), LatestCreated: 1_790_000_000, CheckedAt: checked},
		{Service: "worker", Image: "docker.io/aeolun/homes:latest", Status: protocol.ImageCurrent, Registry: "docker.io",
			RunningDigest: digest("b"), LatestDigest: digest("b"), CheckedAt: checked},
		// Without a container, the local image the Compose file's short name names.
		{Service: "db", Image: "mysql:8", Status: protocol.ImageCurrent, Registry: "docker.io",
			RunningDigest: digest("d"), LatestDigest: digest("d"), CheckedAt: checked},
		// Not on the host at all.
		{Service: "cache", Image: "redis:7", Status: protocol.ImageBehind, Registry: "docker.io",
			LatestDigest: digest("e"), LatestCreated: 1_790_000_000, CheckedAt: checked},
		{Service: "pinned", Image: "quay.io/libpod/busybox@" + digest("a"), Status: protocol.ImagePinned},
		{Service: "built", Status: protocol.ImageLocal, Error: "The service has no image; Compose builds it on the host."},
		{Service: "templated", Image: "${APP_IMAGE}", Status: protocol.ImageUnchecked,
			Error: "The image name uses variables, which Compose resolves when the stack starts."},
		// The registry did not answer: the last good digest and time stay.
		{Service: "mirror", Image: "quay.io/team/mirror:1", Status: protocol.ImageUnknown, Registry: "quay.io",
			LatestDigest: digest("f"), CheckedAt: 1_700_000_000, Error: "dial tcp: i/o timeout",
			Failure: protocol.ImageFailureUnreachable},
	}
	if !reflect.DeepEqual(got.Services, want) {
		t.Fatalf("services:\n got %+v\nwant %+v", got.Services, want)
	}
	if !checker.forced {
		t.Fatal("force was not passed on")
	}
	wantAsked := []string{"docker.io/aeolun/homes:latest", "docker.io/aeolun/homes:latest", "mysql:8", "redis:7", "quay.io/team/mirror:1"}
	if !reflect.DeepEqual(checker.asked, wantAsked) {
		t.Fatalf("asked the registry for %v, want %v", checker.asked, wantAsked)
	}
	wantBuilt := []string{"docker.io/aeolun/homes:latest@" + digest("b"), "redis:7@" + digest("e")}
	if !reflect.DeepEqual(checker.built, wantBuilt) {
		t.Fatalf("build times asked for %v, want only the services behind: %v", checker.built, wantBuilt)
	}
}

// A service is behind when any of its containers runs another image, and
// shows that container's digest.
func TestImagesScaledServiceIsBehindWhenAnyContainerIs(t *testing.T) {
	m, _, _, _ := imageManager(t, []podman.ProjectContainer{
		{Name: "agent-homes_worker_1", Service: "worker", Image: "docker.io/aeolun/homes:latest", ImageID: "new", State: "running"},
		{Name: "agent-homes_worker_2", Service: "worker", Image: "docker.io/aeolun/homes:latest", ImageID: "old", State: "running"},
	})
	got, err := m.Images(context.Background(), "homes", false)
	if err != nil {
		t.Fatal(err)
	}
	worker := got.Services[slices.IndexFunc(got.Services, func(s protocol.ServiceImage) bool { return s.Service == "worker" })]
	if worker.Status != protocol.ImageBehind || worker.RunningDigest != digest("a") {
		t.Fatalf("worker = %+v", worker)
	}
}

func TestImagesWithoutChecksOrRuntime(t *testing.T) {
	m := New(t.TempDir(), "agent", &recordingExecutor{})
	if _, err := m.Save(context.Background(), "homes", imageStack, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Images(context.Background(), "homes", false); !errors.Is(err, errImageChecksUnavailable) {
		t.Fatalf("without image checks: %v", err)
	}
	if _, err := m.Update(context.Background(), "homes", []string{"app"}, nil); !errors.Is(err, errImageChecksUnavailable) {
		t.Fatalf("update without image checks: %v", err)
	}
	m.EnableImageChecks(&fakeImages{}, &fakeChecker{})
	if _, err := m.Images(context.Background(), "homes", false); !errors.Is(err, errImageChecksUnavailable) {
		t.Fatalf("without runtime status: %v", err)
	}
	if _, err := m.Images(context.Background(), "../etc", false); err == nil {
		t.Fatal("an invalid name was accepted")
	}
}

func TestImagesListFailureIsAnError(t *testing.T) {
	m, images, _, _ := imageManager(t, nil)
	images.listErr = errors.New("podman is gone")
	if _, err := m.Images(context.Background(), "homes", false); err == nil || !strings.Contains(err.Error(), "podman is gone") {
		t.Fatalf("err = %v", err)
	}
}

// recreatingExecutor stands in for podman-compose: when it runs, the
// service's container is replaced with one built from image in state.
type recreatingExecutor struct {
	recordingExecutor
	lister  *fakeLister
	project string
	image   string
	state   string
	remove  bool
	// images are the image IDs particular services come back with; others
	// come back with image.
	images map[string]string
}

func (e *recreatingExecutor) Run(ctx context.Context, args []string, dir string, env map[string]string) (string, error) {
	out, err := e.recordingExecutor.Run(ctx, args, dir, env)
	services := args[slices.Index(args, "--force-recreate")+1:]
	var kept []podman.ProjectContainer
	for _, c := range e.lister.containers[e.project] {
		if !slices.Contains(services, c.Service) {
			kept = append(kept, c)
		}
	}
	if !e.remove {
		for _, service := range services {
			image := e.image
			if id, ok := e.images[service]; ok {
				image = id
			}
			kept = append(kept, podman.ProjectContainer{Name: "agent-homes_" + service + "_1", Service: service,
				Image: "docker.io/aeolun/homes:latest", ImageID: image, State: e.state})
		}
	}
	e.lister.containers[e.project] = kept
	return out, err
}

// recreating swaps the manager's executor for one that recreates the
// service from image in state.
func recreating(m *Manager, image, state string) *recreatingExecutor {
	lister := m.runtime.(*fakeLister)
	e := &recreatingExecutor{lister: lister, project: m.project("homes"), image: image, state: state}
	m.executor = e
	return e
}

func TestUpdateRunningStackPullsAndRecreatesTheService(t *testing.T) {
	m, images, checker, _ := imageManager(t, []podman.ProjectContainer{
		{Name: "agent-homes_app_1", Service: "app", Image: "docker.io/aeolun/homes:latest", ImageID: "old", State: "running"},
	})
	executor := recreating(m, "0123456789ab", "running")
	var steps []string
	result, err := m.Update(context.Background(), "homes", []string{"app"}, func(step string) { steps = append(steps, step) })
	if err != nil || !result.Success || result.Operation != "update" || result.Name != "homes" {
		t.Fatalf("update = %+v, %v", result, err)
	}
	if want := []string{protocol.UpdatePulling, protocol.UpdateRecreating}; !reflect.DeepEqual(steps, want) {
		t.Fatalf("steps = %v, want %v", steps, want)
	}
	if !reflect.DeepEqual(images.pulled, []string{"docker.io/aeolun/homes:latest"}) {
		t.Fatalf("pulled %v", images.pulled)
	}
	calls := executor.callsSnapshot()
	wantArgs := []string{"-p", m.project("homes"), "-f", runtimeComposeFile, "up", "-d", "--force-recreate", "app"}
	if len(calls) != 1 || !reflect.DeepEqual(calls[0].args, wantArgs) || calls[0].dir != m.dir("homes") {
		t.Fatalf("compose calls = %+v, want %v", calls, wantArgs)
	}
	if !reflect.DeepEqual(checker.forgotten, []string{"docker.io/aeolun/homes:latest"}) {
		t.Fatalf("forgotten = %v", checker.forgotten)
	}
	for _, line := range []string{"$ podman pull docker.io/aeolun/homes:latest", "0123456789ab", "$ podman-compose " + strings.Join(wantArgs, " "), "ok"} {
		if !strings.Contains(result.Output, line) {
			t.Fatalf("output %q lacks %q", result.Output, line)
		}
	}
	// The update is not an up: the desired state stays as it was.
	stack, err := m.Inspect(context.Background(), "homes")
	if err != nil || stack.Desired != "" {
		t.Fatalf("desired = %q, %v", stack.Desired, err)
	}
}

// podman-compose 1.0.6 exits 0 when `podman run` fails; the update checks
// that the service runs the pulled image.
func TestUpdateFailsWhenTheServiceDoesNotRunTheNewImage(t *testing.T) {
	for _, tc := range []struct {
		name, image, state string
		remove             bool
		want               string
	}{
		{name: "old image", image: "old", state: "running", want: "runs image old, not the pulled 0123456789ab"},
		{name: "not running", image: "0123456789ab", state: "exited", want: "agent-homes_app_1 is exited after the update"},
		{name: "no container", remove: true, want: "app has no container after the update"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _, _, _ := imageManager(t, []podman.ProjectContainer{
				{Name: "agent-homes_app_1", Service: "app", Image: "docker.io/aeolun/homes:latest", ImageID: "old", State: "running"},
			})
			e := recreating(m, tc.image, tc.state)
			e.remove = tc.remove
			result, err := m.Update(context.Background(), "homes", []string{"app"}, nil)
			if err == nil || result.Success || !strings.Contains(result.Output, tc.want) {
				t.Fatalf("update = %+v, %v; want %q", result, err, tc.want)
			}
		})
	}
}

func TestUpdateStoppedStackOnlyPulls(t *testing.T) {
	m, images, _, executor := imageManager(t, []podman.ProjectContainer{
		{Name: "agent-homes_app_1", Service: "app", Image: "docker.io/aeolun/homes:latest", ImageID: "old", State: "exited"},
	})
	var steps []string
	result, err := m.Update(context.Background(), "homes", []string{"db"}, func(step string) { steps = append(steps, step) })
	if err != nil || !result.Success {
		t.Fatalf("update = %+v, %v", result, err)
	}
	if want := []string{protocol.UpdatePulling}; !reflect.DeepEqual(steps, want) {
		t.Fatalf("steps = %v, want %v: a stopped stack is not recreated", steps, want)
	}
	if !reflect.DeepEqual(images.pulled, []string{"mysql:8"}) || len(executor.callsSnapshot()) != 0 {
		t.Fatalf("pulled %v, compose calls %d", images.pulled, len(executor.callsSnapshot()))
	}
	if !strings.Contains(result.Output, "The stack is stopped; db uses the new image when the stack starts.") {
		t.Fatalf("output = %q", result.Output)
	}
}

func TestUpdatePullFailureIsAFailedOperation(t *testing.T) {
	m, images, checker, executor := imageManager(t, []podman.ProjectContainer{
		{Name: "agent-homes_app_1", Service: "app", Image: "docker.io/aeolun/homes:latest", ImageID: "old", State: "running"},
	})
	images.pullErr = errors.New("podman pull: exit status 125: unauthorized")
	result, err := m.Update(context.Background(), "homes", []string{"app"}, nil)
	if err == nil || result.Success || result.Operation != "update" || !strings.Contains(result.Output, "unauthorized") {
		t.Fatalf("update = %+v, %v", result, err)
	}
	if len(executor.callsSnapshot()) != 0 {
		t.Fatal("compose ran after a failed pull")
	}
	if len(checker.forgotten) != 1 {
		t.Fatalf("forgotten = %v", checker.forgotten)
	}
}

func TestUpdateRefusesWhatCannotBePulled(t *testing.T) {
	m, images, _, _ := imageManager(t, nil)
	for service, want := range map[string]string{
		"nope":      `has no service "nope"`,
		"pinned":    "its image is pinned",
		"built":     "Compose builds it on the host",
		"templated": "uses variables",
	} {
		if _, err := m.Update(context.Background(), "homes", []string{service}, nil); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("update %s: %v, want %q", service, err, want)
		}
	}
	if len(images.pulled) != 0 {
		t.Fatalf("pulled %v", images.pulled)
	}
}

func TestFailureKindsMapToTheProtocol(t *testing.T) {
	for in, want := range map[imagecheck.Failure]string{
		"":                     "",
		imagecheck.Denied:      protocol.ImageFailureDenied,
		imagecheck.NotFound:    protocol.ImageFailureNotFound,
		imagecheck.Unreachable: protocol.ImageFailureUnreachable,
	} {
		if got := failureKind(in); got != want {
			t.Errorf("failureKind(%q) = %q, want %q", in, got, want)
		}
	}
}

// Updating several services pulls each distinct image once, then recreates
// them in one Compose call, in the Compose file's order.
func TestUpdateSeveralServicesPullsAllThenRecreatesTogether(t *testing.T) {
	m, images, checker, _ := imageManager(t, []podman.ProjectContainer{
		{Name: "agent-homes_app_1", Service: "app", Image: "docker.io/aeolun/homes:latest", ImageID: "old", State: "running"},
		{Name: "agent-homes_worker_1", Service: "worker", Image: "docker.io/aeolun/homes:latest", ImageID: "old", State: "running"},
		{Name: "agent-homes_db_1", Service: "db", Image: "docker.io/library/mysql:8", ImageID: "mysql", State: "running"},
	})
	images.ids = map[string]string{"docker.io/library/mysql:8": "mysql-new"}
	executor := recreating(m, "0123456789ab", "running")
	executor.images = map[string]string{"db": "mysql-new"}
	var steps []string
	result, err := m.Update(context.Background(), "homes", []string{"db", "worker", "app", "app"}, func(step string) { steps = append(steps, step) })
	if err != nil || !result.Success {
		t.Fatalf("update = %+v, %v", result, err)
	}
	if want := []string{protocol.UpdatePulling, protocol.UpdateRecreating}; !reflect.DeepEqual(steps, want) {
		t.Fatalf("steps = %v, want %v", steps, want)
	}
	pulled := images.pulledSnapshot()
	slices.Sort(pulled)
	if want := []string{"docker.io/aeolun/homes:latest", "docker.io/library/mysql:8"}; !reflect.DeepEqual(pulled, want) {
		t.Fatalf("pulled %v, want each image once: %v", pulled, want)
	}
	calls := executor.callsSnapshot()
	wantArgs := []string{"-p", m.project("homes"), "-f", runtimeComposeFile, "up", "-d", "--force-recreate", "app", "worker", "db"}
	if len(calls) != 1 || !reflect.DeepEqual(calls[0].args, wantArgs) {
		t.Fatalf("compose calls = %+v, want one: %v", calls, wantArgs)
	}
	if len(checker.forgotten) != 2 {
		t.Fatalf("forgotten = %v", checker.forgotten)
	}
	// The output follows the services' order, whatever order the pulls finish in.
	homes := strings.Index(result.Output, "$ podman pull docker.io/aeolun/homes:latest\n0123456789ab\n")
	mysql := strings.Index(result.Output, "$ podman pull docker.io/library/mysql:8\nmysql-new\n")
	if homes < 0 || mysql < homes {
		t.Fatalf("output = %q", result.Output)
	}
}

// A failed pull stops the update before any container is touched, and every
// failed pull is reported.
func TestUpdateSeveralServicesRecreatesNothingWhenAPullFails(t *testing.T) {
	m, images, checker, executor := imageManager(t, []podman.ProjectContainer{
		{Name: "agent-homes_app_1", Service: "app", Image: "docker.io/aeolun/homes:latest", ImageID: "old", State: "running"},
		{Name: "agent-homes_db_1", Service: "db", Image: "docker.io/library/mysql:8", ImageID: "mysql", State: "running"},
	})
	images.pullErrs = map[string]error{
		"docker.io/library/mysql:8": errors.New("exit status 125: manifest unknown"),
		"quay.io/team/mirror:1":     errors.New("exit status 125: unauthorized"),
	}
	result, err := m.Update(context.Background(), "homes", []string{"app", "db", "mirror"}, nil)
	if err == nil || result.Success {
		t.Fatalf("update = %+v, %v", result, err)
	}
	for _, want := range []string{"pull docker.io/library/mysql:8: exit status 125: manifest unknown", "pull quay.io/team/mirror:1: exit status 125: unauthorized"} {
		if !strings.Contains(err.Error(), want) || !strings.Contains(result.Output, want) {
			t.Errorf("error %q / output %q lack %q", err, result.Output, want)
		}
	}
	if !strings.Contains(result.Output, "Nothing was recreated") {
		t.Fatalf("output = %q", result.Output)
	}
	if calls := executor.callsSnapshot(); len(calls) != 0 {
		t.Fatalf("compose ran after a failed pull: %+v", calls)
	}
	if len(images.pulledSnapshot()) != 3 || len(checker.forgotten) != 3 {
		t.Fatalf("pulled %v, forgotten %v: every image is tried and forgotten", images.pulledSnapshot(), checker.forgotten)
	}
}

func TestUpdateSeveralServicesChecksEachRunsItsImage(t *testing.T) {
	m, images, _, _ := imageManager(t, []podman.ProjectContainer{
		{Name: "agent-homes_app_1", Service: "app", Image: "docker.io/aeolun/homes:latest", ImageID: "old", State: "running"},
		{Name: "agent-homes_db_1", Service: "db", Image: "docker.io/library/mysql:8", ImageID: "mysql", State: "running"},
	})
	images.ids = map[string]string{"docker.io/library/mysql:8": "mysql-new"}
	// db comes back on its old image.
	executor := recreating(m, "0123456789ab", "running")
	executor.images = map[string]string{"db": "mysql"}
	result, err := m.Update(context.Background(), "homes", []string{"app", "db"}, nil)
	if err == nil || result.Success || !strings.Contains(result.Output, "agent-homes_db_1 runs image mysql, not the pulled mysql-new") || strings.Contains(result.Output, "app_1 runs") {
		t.Fatalf("update = %+v, %v", result, err)
	}
}

func TestUpdateSeveralServicesOfAStoppedStackOnlyPulls(t *testing.T) {
	m, images, _, executor := imageManager(t, nil)
	result, err := m.Update(context.Background(), "homes", []string{"db", "cache"}, nil)
	if err != nil || !result.Success || len(executor.callsSnapshot()) != 0 || len(images.pulledSnapshot()) != 2 {
		t.Fatalf("update = %+v, %v, compose calls %d", result, err, len(executor.callsSnapshot()))
	}
	if !strings.Contains(result.Output, "The stack is stopped; db and cache use the new images when the stack starts.") {
		t.Fatalf("output = %q", result.Output)
	}
}

func TestUpdateRefusesTheWholeListForOneBadService(t *testing.T) {
	m, images, _, _ := imageManager(t, nil)
	for _, tc := range []struct {
		names []string
		want  string
	}{
		{nil, "no service to update"},
		{[]string{"app", "pinned"}, "service pinned cannot be updated"},
		{[]string{"app", "nope"}, `has no service "nope"`},
	} {
		if _, err := m.Update(context.Background(), "homes", tc.names, nil); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("update %v: %v, want %q", tc.names, err, tc.want)
		}
	}
	if len(images.pulledSnapshot()) != 0 {
		t.Fatalf("pulled %v", images.pulledSnapshot())
	}
}

func TestServiceList(t *testing.T) {
	for want, names := range map[string][]string{"app": {"app"}, "app and db": {"app", "db"}, "app, db and cache": {"app", "db", "cache"}} {
		targets := make([]serviceImage, len(names))
		for i, name := range names {
			targets[i].service = name
		}
		if got := serviceList(targets); got != want {
			t.Errorf("serviceList(%v) = %q, want %q", names, got, want)
		}
	}
}
