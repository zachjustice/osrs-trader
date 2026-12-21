package e2e

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness/hermetic"
)

type qaEvent struct {
	Event         string `json:"event"`
	BaseURL       string `json:"base_url"`
	FakeStripeURL string `json:"fake_stripe_url"`
	JournalPath   string `json:"journal_path"`
}

// TestProductionBrowserJourneysUseQAHTTPSDeployment runs each
// web/tests/*.production.pw.ts spec with Chromium against a compiled
// tools/qa deployment. Each spec and viewport gets a fresh journal and
// per-address mail and sign-in budgets; Account-change journeys can create
// two Accounts without other viewports consuming their registration budget.
// Every QA event is appended to the file
// FLIP_QA_EVENTS names, so a spec reads delivered links from mail events.
//
// Sharing no deployment, the journeys run concurrently. Each Playwright run
// empties its output directory when it starts, so each project gets its own.
// At most journeyConcurrency() run at once, whatever -parallel says.
func TestProductionBrowserJourneysUseQAHTTPSDeployment(t *testing.T) {
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	flipBin := os.Getenv("FLIP_BIN")
	if !filepath.IsAbs(flipBin) {
		t.Fatal("FLIP_BIN must be an absolute path to the compiled flip binary")
	}
	playwright := filepath.Join(root, "web", "node_modules", ".bin", "playwright")
	if _, err := os.Stat(playwright); err != nil {
		t.Fatalf("production browser journeys need web dependencies: %v", err)
	}
	specs, err := filepath.Glob(filepath.Join(root, "web", "tests", "*.production.pw.ts"))
	if err != nil || len(specs) == 0 {
		t.Fatalf("no production browser journeys found: %v", err)
	}
	// A launcher builds missing page shells itself, and concurrent launchers
	// would race to rebuild the same directory.
	if _, err := os.Stat(filepath.Join(filepath.Dir(flipBin), "..", "web", "dist", "index.html")); err != nil {
		t.Fatalf("production browser journeys need web/dist beside FLIP_BIN (e2e/setup.sh builds it): %v", err)
	}

	qaBin := filepath.Join(t.TempDir(), "qa")
	build := exec.Command("go", "build", "-o", qaBin, "./tools/qa")
	build.Dir = filepath.Join(root, "e2e")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build e2e/tools/qa: %v\n%s", err, output)
	}
	stripeBin := filepath.Join(t.TempDir(), "fakestripe")
	stripeBuild := exec.Command("go", "build", "-o", stripeBin, "./cmd/fakestripe")
	stripeBuild.Dir = root
	if output, err := stripeBuild.CombinedOutput(); err != nil {
		t.Fatalf("build fake Stripe: %v\n%s", err, output)
	}
	seeds := map[string]string{}
	for _, tool := range []string{"seed-character-slot", "seed-usage-idea"} {
		seeds[tool] = filepath.Join(t.TempDir(), tool)
		seedBuild := exec.Command("go", "build", "-o", seeds[tool], "./tools/"+tool)
		seedBuild.Dir = filepath.Join(root, "e2e")
		if output, err := seedBuild.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", tool, err, output)
		}
	}

	slots := make(chan struct{}, journeyConcurrency())
	for _, spec := range specs {
		name := strings.TrimSuffix(filepath.Base(spec), ".production.pw.ts")
		for _, project := range []string{"phone-390", "tablet-768", "desktop-1440"} {
			t.Run(name+"/"+project, func(t *testing.T) {
				t.Parallel()
				// Registered before startQA's cleanup, so the slot frees only
				// once the deployment has stopped.
				slots <- struct{}{}
				t.Cleanup(func() { <-slots })
				clockFile := ""
				if name == "billing-boundary" || name == "billing-interval" || name == "billing-reduction" || name == "billing-grace" {
					clockFile = filepath.Join(t.TempDir(), "clock")
					if err := os.WriteFile(clockFile, []byte(fmt.Sprint(time.Now().Unix())), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				baseURL, stripeURL, events, journalPath, diagnostics := startQA(t, qaBin, root, flipBin, map[bool]string{true: stripeBin, false: ""}[strings.HasPrefix(name, "billing")], clockFile)
				artifacts := filepath.Join(root, "web", "test-results", "production", name, project)
				browser := exec.Command(playwright, "test", "--config", "playwright.production.config.ts", "--project", project, "--output", artifacts, filepath.Base(spec))
				browser.Dir = filepath.Join(root, "web")
				browser.Env = os.Environ()
				for name, value := range map[string]string{
					"FLIP_QA_BASE_URL": baseURL, "FLIP_QA_STRIPE_URL": stripeURL, "FLIP_QA_EVENTS": events, "FLIP_QA_JOURNAL": journalPath,
					"FLIP_QA_CLOCK_FILE": clockFile,
					"FLIP_QA_SEED_SLOT":  seeds["seed-character-slot"], "FLIP_QA_SEED_IDEA": seeds["seed-usage-idea"],
				} {
					browser.Env = withEnv(browser.Env, name, value)
				}
				if output, err := browser.CombinedOutput(); err != nil {
					t.Fatalf("production %s/%s browser journey: %v\n%s\nQA diagnostics:\n%s", name, project, err, output, diagnostics.String())
				}
			})
		}
	}
}

// journeyConcurrency is one journey per two usable CPUs. Each journey is a QA
// deployment plus Chromium; more than that finishes no sooner, and contention
// slows Argon2id sign-ins and rendering past the pages' 5s assertions.
func journeyConcurrency() int {
	return max(1, runtime.GOMAXPROCS(0)/2)
}

// startQA starts one launcher, waits for its ready event, and keeps copying
// its event stream to a file until the launcher stops at cleanup.
func startQA(t *testing.T, qaBin, root, flipBin, stripeBin string, clockFile ...string) (string, string, string, string, *hermetic.LockedBuffer) {
	t.Helper()
	events := filepath.Join(t.TempDir(), "qa-events.ndjson")
	qaArgs := []string{"-json", "-addr", "127.0.0.1:0", "-root", root, "-bin", flipBin}
	if stripeBin != "" {
		qaArgs = append(qaArgs, "-stripe-bin", stripeBin)
	}
	if len(clockFile) > 0 && clockFile[0] != "" {
		qaArgs = append(qaArgs, "-clock-file", clockFile[0])
	}
	event, diagnostics, err := launchQA(t, qaBin, qaArgs, events)
	if err != nil {
		t.Fatalf("start e2e/tools/qa: %v\n%s", err, diagnostics.String())
	}
	return event.BaseURL, event.FakeStripeURL, events, event.JournalPath, diagnostics
}

// launchQA waits for the ready event or the launcher to exit. On exit, both
// output streams are drained before the caller reads the diagnostics.
func launchQA(t *testing.T, qaBin string, qaArgs []string, events string) (qaEvent, *hermetic.LockedBuffer, error) {
	t.Helper()
	diagnostics := &hermetic.LockedBuffer{}
	sink, err := os.Create(events)
	if err != nil {
		return qaEvent{}, diagnostics, err
	}
	qa := exec.Command(qaBin, qaArgs...)
	qa.Stderr = diagnostics
	stdout, err := qa.StdoutPipe()
	if err != nil {
		sink.Close()
		return qaEvent{}, diagnostics, err
	}
	if err := qa.Start(); err != nil {
		stdout.Close()
		sink.Close()
		return qaEvent{}, diagnostics, err
	}
	ready := make(chan qaEvent, 1)
	readErr := make(chan error, 1)
	fail := func(err error) {
		select {
		case readErr <- err:
		default:
		}
	}
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		defer sink.Close()
		defer stdout.Close()
		scanner := bufio.NewScanner(stdout)
		announced := false
		for scanner.Scan() {
			line := scanner.Bytes()
			if _, err := sink.Write(append(append([]byte{}, line...), '\n')); err != nil {
				fail(fmt.Errorf("record QA event: %w", err))
				return
			}
			var event qaEvent
			if err := json.Unmarshal(line, &event); err != nil {
				fail(fmt.Errorf("decode QA event: %w", err))
				continue
			}
			if event.Event == "ready" && !announced {
				announced = true
				ready <- event
			}
		}
		if err := scanner.Err(); err != nil {
			fail(fmt.Errorf("read QA events: %w", err))
		}
	}()
	done := make(chan struct{})
	var exitErr error
	go func() {
		<-copied
		exitErr = qa.Wait()
		close(done)
	}()
	stop := func() {
		select {
		case <-done:
			return
		default:
		}
		_ = qa.Process.Signal(os.Interrupt)
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			_ = qa.Process.Kill()
			<-done
		}
	}
	t.Cleanup(stop)

	select {
	case event := <-ready:
		return event, diagnostics, nil
	case err := <-readErr:
		stop()
		return qaEvent{}, diagnostics, err
	case <-done:
		if exitErr != nil {
			return qaEvent{}, diagnostics, fmt.Errorf("QA exited before reporting ready: %w", exitErr)
		}
		return qaEvent{}, diagnostics, fmt.Errorf("QA exited before reporting ready")
	case <-time.After(hermetic.QAStartupTimeout):
		stop()
		return qaEvent{}, diagnostics, fmt.Errorf("QA did not report ready within %s", hermetic.QAStartupTimeout)
	}
}

func withEnv(env []string, name, value string) []string {
	prefix := name + "="
	without := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if !strings.HasPrefix(entry, prefix) {
			without = append(without, entry)
		}
	}
	return append(without, prefix+value)
}
