package watch

import (
	"fmt"
	"runtime"
	"testing"

	"github.com/razvan-grq/kvasir/internal/bus"
)

func TestWakeResultOverridesOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires sh")
	}
	job := dispatchJob{ev: WakeEvent{Type: WakeReady}}
	for _, rule := range []string{"INCOMPLETE_TURN", "INTERNAL"} {
		script := fmt.Sprintf(`if test -n "$KVASIR_WAKE_RESULT_FILE"; then echo '{"rule":"%s","exit":%d}' > "$KVASIR_WAKE_RESULT_FILE"; fi
 echo 'error [SESSION_BUSY]: /CONTEXT_MISSING
 next line' >&2
 exit %d`, rule, bus.ExitConflict, bus.ExitConflict)
		err := (ExecNotifier{}).WakeEvent(t.Context(), job.ev, []string{"sh", "-c", script})
		if err == nil || isIncompleteTurnError(job, err) != (rule == "INCOMPLETE_TURN") || isBusyError(err) || isContextMissingError(err) {
			t.Fatalf("%s misclassified: %v", rule, err)
		}
	}
}
