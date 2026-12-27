// ENGMODEL-OWNER-UNIT: FU-APP-WEB

package webscope

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/labeth/open-dso-core/sample"
	"github.com/labeth/open-dso-core/superres"
	"github.com/labeth/open-dso-core/webserver"
	"github.com/labeth/open-sds1000cml/app/internal/board/acq"
	engine "github.com/labeth/open-sds1000cml/app/internal/scopeapi"
)

// fpgaStackBody is the request: an engine request plus an optional "match",
// which builds the template qualifier from the latest frame around the
// trigger (ADR-STACKING-TEMPLATE-QUALIFIER).
type fpgaStackBody struct {
	engine.FPGAStackRequest
	Match *struct {
		Points    int     `json:"points"`
		Tolerance float64 `json:"tolerance"`
	} `json:"match,omitempty"`
}

// frameTemplate builds the template from the align channel of the latest frame.
// TRLC-LINKS: REQ-SDS-141
func (s *Scope) frameTemplate(cfg engine.FPGAStackRequest, points int, tolerance float64) (superres.FPGATemplate, error) {
	var sig []float64
	var sampleS, edgeX float64
	pairs := false
	s.sc.WithFrame(func(f *sample.Frame) {
		if f == nil || f.Flags.Has(sample.Envelope) || f.Len() < 8 {
			return
		}
		if pairs = f.Content == sample.PeakPairs; pairs {
			return
		}
		t := acq.TraceOf(f, int(cfg.Stack.Channel))
		if t == nil {
			return
		}
		codes, fine := t.Codes8, t.Precision
		a, b, at := superres.TemplateStretch(f.Len(), f.TriggerAt)
		sig = make([]float64, b-a)
		if len(fine) >= f.Len() { // the record's kind once, not a sample
			for i, v := range fine[a:b] {
				sig[i] = float64(v) * (1.0 / 256) // exact: a power of two
			}
		} else {
			for i, v := range codes[a:b] {
				sig[i] = float64(v)
			}
		}
		sampleS, edgeX = f.SampleS, at
	})
	if pairs {
		return superres.FPGATemplate{}, errors.New("the picture is of minima and maxima, not of samples: a faster timebase is needed to match the waveform")
	}
	if sig == nil {
		return superres.FPGATemplate{}, errors.New("no frame to take a template from")
	}
	return superres.BuildFPGATemplate(sig, sampleS, edgeX, float64(cfg.Stack.Level), cfg.Stack.Falling, points, tolerance)
}

// fpgaStackSource is an FPGA stacking session (ADR-STACKING-IMAGE-SPLIT):
// the board's on the core's cycle (WithStacker), or the engine's.
type fpgaStackSource = FPGAStacker

// POST /api/superres/fpga {"stack":{...},"records":N} switches to the stacking
// image, stacks N fresh records in the FPGA, restores the general image and
// returns the stack. Live acquisition pauses for the session.
// TRLC-LINKS: REQ-SDS-141
func (s *Scope) fpgaStackRoutes(source fpgaStackSource) []webserver.Route {
	var routes []webserver.Route
	add := func(pattern string, h http.HandlerFunc) {
		routes = append(routes, webserver.Route{Pattern: pattern, Feature: "fpga_stack", Handler: h})
	}
	if source == nil {
		return nil
	}
	add("POST /api/superres/fpga", func(w http.ResponseWriter, r *http.Request) {
		var body fpgaStackBody
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var extra any
		if err := decoder.Decode(&extra); err != io.EOF {
			http.Error(w, "expected one request", http.StatusBadRequest)
			return
		}
		req := body.FPGAStackRequest
		if m := body.Match; m != nil && m.Points > 0 {
			tpl, err := s.frameTemplate(req, m.Points, m.Tolerance)
			if err != nil {
				http.Error(w, "match: "+err.Error(), http.StatusConflict)
				return
			}
			req.Stack.Template = make([]int, len(tpl.Values))
			for i, v := range tpl.Values {
				req.Stack.Template[i] = int(v)
			}
			req.Stack.TemplateStride, req.Stack.TemplatePre, req.Stack.TemplateThreshold = tpl.Stride, tpl.Pre, tpl.Threshold
		}
		// Individual hardware operations have deadlines; a progressing large
		// stack may legitimately take longer than five minutes.
		res, err := source.FPGAStack(r.Context(), req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		webserver.WriteJSON(w, struct {
			engine.FPGAStackResult
			Template []int `json:"template,omitempty"`
			Stride   int   `json:"template_stride,omitempty"`
			Pre      int   `json:"template_pre,omitempty"`
			Limit    int   `json:"template_threshold,omitempty"`
		}{res, req.Stack.Template, req.Stack.TemplateStride, req.Stack.TemplatePre, req.Stack.TemplateThreshold})
	})
	return routes
}
