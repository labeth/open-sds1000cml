// ENGMODEL-OWNER-UNIT: FU-APP-BUS

package bus

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// The scope keeps no kernel log, so what ended a worker is told by the
// application: the memory there was, how the kernel ranks both processes when it is
// out of it, and whether the thread that started the worker (its end ends the
// worker, Pdeathsig) is there. A dead worker's own figures are gone and its memory is
// free again, so the last look before is told too.
//
// The worker keeps the kernel's usual rank. Linux 3.2 out of memory picks the
// application, the largest, and ends a child with memory of its own in its place, the
// worker. Only a worker it may never end (oom_score_adj -1000) is passed over, and the
// application goes instead: the restart is the same, but without the setup saved, the
// front end left in order and this line.

// lossLookEvery is how often the figures are looked at while the worker lives.
const lossLookEvery = 3 * time.Second

// workerWatch looks at the memory of the application and its worker.
type workerWatch struct {
	worker, thread int // the worker's process, the thread that started it
	last           atomic.Pointer[workerLook]
}

type workerLook struct {
	at   time.Time
	text string
}

// run looks until ended.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-035
func (w *workerWatch) run(ended <-chan struct{}) {
	tick := time.NewTicker(lossLookEvery)
	defer tick.Stop()
	for {
		w.last.Store(&workerLook{time.Now(), w.look()})
		select {
		case <-ended:
			return
		case <-tick.C:
		}
	}
}

// look is the memory and both processes as they are now.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-035
func (w *workerWatch) look() string {
	free, room := "?", "?"
	if b, err := os.ReadFile("/proc/meminfo"); err == nil {
		free = procField(b, "MemFree:")
		if n, ok := roomOf(b); ok {
			room = strconv.Itoa(n>>10) + " kB"
		}
	}
	return fmt.Sprintf("MemFree %s, to be had %s; app %s; worker %s", free, room, procLook(os.Getpid()), procLook(w.worker))
}

// tell is the whole line for a worker lost for err.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-035
func (w *workerWatch) tell(err error) string {
	thread := "alive"
	if _, serr := os.Stat(fmt.Sprintf("/proc/self/task/%d", w.thread)); serr != nil {
		thread = "gone"
	}
	s := fmt.Sprintf("bus: acquisition worker %d is lost: %v; now %s; the thread that started it is %s", w.worker, err, w.look(), thread)
	if l := w.last.Load(); l != nil {
		s += fmt.Sprintf("; %.1f s before: %s", time.Since(l.at).Seconds(), l.text)
	}
	return s
}

// procLook is process pid's oom_score and resident memory.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-035
func procLook(pid int) string {
	dir := "/proc/" + strconv.Itoa(pid)
	score, err := os.ReadFile(dir + "/oom_score") //nolint:gosec // G304: a process of this program
	if err != nil {
		return "gone"
	}
	status, _ := os.ReadFile(dir + "/status") //nolint:gosec // G304: a process of this program; gone since: the field reads "?"
	return "oom_score " + strings.TrimSpace(string(score)) + " VmRSS " + procField(status, "VmRSS:")
}

// procField is the rest of the line of a /proc file that starts with name.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-035
func procField(b []byte, name string) string {
	for l := range strings.Lines(string(b)) {
		if v, ok := strings.CutPrefix(l, name); ok {
			return strings.TrimSpace(v)
		}
	}
	return "?"
}
