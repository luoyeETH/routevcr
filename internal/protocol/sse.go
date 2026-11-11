package protocol

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// SSEEvent represents a single Server-Sent Events frame.
type SSEEvent struct {
	Event string `json:"event,omitempty"`
	Data  string `json:"data"`
	ID    string `json:"id,omitempty"`
	Retry int    `json:"retry,omitempty"`
}

// IsDone reports whether this frame is the OpenAI `[DONE]` sentinel.
func (e SSEEvent) IsDone() bool {
	return strings.TrimSpace(e.Data) == "[DONE]"
}

// SSEReader parses SSE streams incrementally without bufio.Scanner line size caps.
type SSEReader struct {
	r *bufio.Reader
}

// NewSSEReader wraps r in a streaming SSE reader.
func NewSSEReader(r io.Reader) *SSEReader {
	if br, ok := r.(*bufio.Reader); ok {
		return &SSEReader{r: br}
	}
	return &SSEReader{r: bufio.NewReaderSize(r, 32*1024)}
}

// Next returns the next SSE frame from the stream, or io.EOF when finished.
func (s *SSEReader) Next() (SSEEvent, error) {
	var (
		ev      SSEEvent
		dataBuf []string
		hasAny  bool
	)

	for {
		line, err := s.r.ReadString('\n')
		if err != nil && err != io.EOF {
			return SSEEvent{}, err
		}

		// Trim trailing \r\n or \n.
		line = strings.TrimSuffix(line, "\n")
		line = strings.TrimSuffix(line, "\r")

		if line == "" {
			if hasAny {
				ev.Data = strings.Join(dataBuf, "\n")
				return ev, nil
			}
			if err == io.EOF {
				return SSEEvent{}, io.EOF
			}
			continue
		}

		// Lines starting with ':' are SSE comments / keep-alives.
		if !strings.HasPrefix(line, ":") {
			field, value, found := strings.Cut(line, ":")
			if found && strings.HasPrefix(value, " ") {
				value = value[1:]
			}
			switch field {
			case "event":
				ev.Event = value
				hasAny = true
			case "data":
				dataBuf = append(dataBuf, value)
				hasAny = true
			case "id":
				ev.ID = value
				hasAny = true
			case "retry":
				if ms, convErr := strconv.Atoi(strings.TrimSpace(value)); convErr == nil {
					ev.Retry = ms
					hasAny = true
				}
			}
		}

		if err == io.EOF {
			if hasAny {
				ev.Data = strings.Join(dataBuf, "\n")
				return ev, nil
			}
			return SSEEvent{}, io.EOF
		}
	}
}

// SSEWriter writes formatted SSE frames and flushes immediately when backed by an http.Flusher.
type SSEWriter struct {
	w       io.Writer
	flusher http.Flusher
}

// NewSSEWriter constructs an SSEWriter over w.
func NewSSEWriter(w io.Writer) *SSEWriter {
	f, _ := w.(http.Flusher)
	return &SSEWriter{w: w, flusher: f}
}

// WriteEvent emits a single SSE frame followed by a blank line and flushes.
func (w *SSEWriter) WriteEvent(ev SSEEvent) error {
	var sb strings.Builder
	if ev.ID != "" {
		sb.WriteString("id: ")
		sb.WriteString(ev.ID)
		sb.WriteByte('\n')
	}
	if ev.Event != "" {
		sb.WriteString("event: ")
		sb.WriteString(ev.Event)
		sb.WriteByte('\n')
	}
	if ev.Retry > 0 {
		sb.WriteString("retry: ")
		sb.WriteString(strconv.Itoa(ev.Retry))
		sb.WriteByte('\n')
	}
	lines := strings.Split(ev.Data, "\n")
	for _, l := range lines {
		sb.WriteString("data: ")
		sb.WriteString(l)
		sb.WriteByte('\n')
	}
	sb.WriteByte('\n')

	if _, err := io.WriteString(w.w, sb.String()); err != nil {
		return fmt.Errorf("write sse event: %w", err)
	}
	if w.flusher != nil {
		w.flusher.Flush()
	}
	return nil
}

// WriteComment emits an SSE keep-alive comment line.
func (w *SSEWriter) WriteComment(comment string) error {
	if _, err := io.WriteString(w.w, ": "+comment+"\n\n"); err != nil {
		return err
	}
	if w.flusher != nil {
		w.flusher.Flush()
	}
	return nil
}
