// The review gate: the human approval step between `strata plan` and
// `strata apply`. The CLI prints the exact artifact for review — the payload,
// the change summary, and each delta's risk classification, alongside the
// hashes that lock it to what was published — and proceeds only on an
// explicit interactive confirmation or the --yes flag. --yes is the
// settled-attempt attestation: it asserts that the review happened and the
// prior attempt genuinely settled, and is not itself the review — the
// pipeline reviews the exact artifact (payload and hashes) before applying.
package cli

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"strata/internal/publish"
)

// stdin is the reader the interactive confirmation reads from. It is a
// package var so tests can drive the interactive path deterministically;
// production reads the process's standard input.
var stdin io.Reader = os.Stdin

// reviewBound bounds the interactive confirmation — the prompt is the last
// preflight step and must never block forever. It is a package var so tests
// can shrink it; production uses 30 seconds, matching the other phases.
var reviewBound = 30 * time.Second

// confirmInteractive reads one confirmation line from in, bounded by bound.
// It returns false — refusing — on timeout, signal, read error, EOF, or any
// answer other than "y"/"yes", so the gate can never hang or slip past the
// approval. Only "y"/"yes" (trimmed, case-insensitive) confirm.
func confirmInteractive(in io.Reader, bound time.Duration) bool {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(signals)
	return confirmInteractiveWithSignals(in, bound, signals)
}

// confirmInteractiveWithSignals is the test-injectable core of the gate:
// the signal channel is supplied by the caller so a test can drive the
// signal path directly. On the non-answer paths (timeout, signal, read
// error, EOF) the goroutine stays blocked in scanner.Scan until `in`
// answers or the process exits — a deliberate, process-lifetime-bounded
// leak: there is no portable way to cancel an arbitrary io.Reader's Read,
// and the caller exits (or re-execs) immediately after the gate refuses.
func confirmInteractiveWithSignals(in io.Reader, bound time.Duration, signals <-chan os.Signal) bool {
	type answer struct {
		text string
		ok   bool
	}
	ch := make(chan answer, 1)
	go func() {
		scanner := bufio.NewScanner(in)
		if scanner.Scan() {
			ch <- answer{scanner.Text(), true}
		} else {
			ch <- answer{"", false}
		}
	}()
	select {
	case a := <-ch:
		if !a.ok {
			return false
		}
		text := strings.ToLower(strings.TrimSpace(a.text))
		return text == "y" || text == "yes"
	case <-time.After(bound):
		return false
	case <-signals:
		return false
	}
}

// reviewGate prints the review block and returns whether the developer
// approved: the --yes flag (attestation) or an interactive "y"/"yes" typed
// at the prompt. Anything else — a "no", an empty line, end of input, a
// stalled prompt, or a signal — refuses. The caller executes nothing when
// the gate refuses.
func reviewGate(art *publish.Artifact, artifactSHA256 string, yes bool, in io.Reader, out io.Writer) bool {
	_, _ = fmt.Fprintln(out, "apply: reviewing exact artifact")
	printLine := func(label, value string) {
		_, _ = fmt.Fprintf(out, "  %-23s %s\n", label+":", value)
	}
	printLine("engine", art.Engine)
	printLine("target", art.Target)
	printLine("artifact sha256", artifactSHA256)
	printLine("payload sha256", art.PayloadSHA256)
	printLine("desired-state sha256", art.DesiredStateSHA256)
	printLine("snapshot sha256", art.SnapshotSHA256)
	printLine("classification", art.Classification())
	printLine("nonce", art.PublishedNonce)
	_, _ = fmt.Fprintln(out, "apply: payload:")
	_, _ = fmt.Fprintln(out, art.Payload)
	_, _ = fmt.Fprintln(out, "apply: change summary:")
	if len(art.Steps) == 0 && strings.TrimSpace(art.Summary) == "" {
		_, _ = fmt.Fprintln(out, "(empty plan)")
	} else if strings.TrimSpace(art.Summary) == "" {
		_, _ = fmt.Fprintln(out, "(no change summary)")
	} else {
		_, _ = fmt.Fprintln(out, art.Summary)
	}
	_, _ = fmt.Fprintf(out, "apply: deltas (%d):\n", len(art.Steps))
	for _, s := range art.Steps {
		_, _ = fmt.Fprintf(out, "  - %s (%s, %s) [%s]: %s\n", s.Object, s.Kind, s.Phase, s.Classification(), s.Reason)
	}
	if yes {
		return true
	}
	_, _ = fmt.Fprint(out, "apply: confirm this plan? [y/N] ")
	return confirmInteractive(in, reviewBound)
}
