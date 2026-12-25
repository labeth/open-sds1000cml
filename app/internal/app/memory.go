// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

// memoryUse is one line of the scope's memory table: what is held, and the
// most it takes.
type memoryUse struct {
	what  string
	bytes int
}

// The long records' memories (budget.record_slots and record_slot of
// profile.yaml): each sample has a code and a 16-bit precision word.
const (
	recordSlots    = 3
	recordSamples  = 2 << 20
	bytesPerSample = 3
)

// memoryTable is what the program holds when all of it is in use at once: on
// the longest record, one stopped on, one being read and one a bus search
// works on, while a page, a picture and a SCPI program are served. The lines
// under the records are what TestTheScopeLivesInItsMemory measures, rounded
// up. What the collector has not freed yet comes on top: the worst sum and that
// have to stay within appMemoryLimit. A super-resolution stacks short records,
// whose decode is little beside it.
var memoryTable = []memoryUse{
	{"the long records", recordSlots * recordSamples * bytesPerSample},
	{"the program at rest: tables, screen, short frames", 4 << 20},
	{"a decode's edges, spans and packets, a bus search's, or a super-resolution", 7 << 20},
	{"a picture drawn for a page or a program", 3 << 20},
	{"a SCPI waveform", 3 << 20},
	{"the pages' replies on their way", 2 << 20},
}

// gcPercent is the garbage the heap may gather before a collection, in percent
// of what is live: the worst sum with it stays within appMemoryLimit. The
// runtime's own 100 lets the heap double for nothing.
const gcPercent = 50

// worstMemory is the table's sum.
// TRLC-LINKS: REQ-SDS-164
func worstMemory() (sum int) {
	for _, u := range memoryTable {
		sum += u.bytes
	}
	return sum
}
