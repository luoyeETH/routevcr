package ui

import (
	_ "embed"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/luoyeETH/routevcr/internal/budget"
	"github.com/luoyeETH/routevcr/internal/router"
	"github.com/luoyeETH/routevcr/internal/telemetry"
	"github.com/luoyeETH/routevcr/internal/vcr"
)

//go:embed assets/index.html
var indexHTML []byte

// DataSource supplies read-only snapshots to the embedded inspector UI and JSON APIs.
type DataSource struct {
	VCRMode   func() string
	Traces    *telemetry.TraceStore
	Budgets   *budget.Breaker
	Router    *router.Router
	Cassettes *vcr.Store
}

// Register mounts the embedded SPA at uiPath and JSON inspector APIs under /api/*.
func Register(mux *http.ServeMux, uiPath string, src DataSource) {
	if uiPath == "" {
		uiPath = "/ui"
	}
	if !strings.HasPrefix(uiPath, "/") {
		uiPath = "/" + uiPath
	}

	serveIndex := func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(indexHTML)
	}

	mux.HandleFunc(uiPath, serveIndex)
	if !strings.HasSuffix(uiPath, "/") {
		mux.HandleFunc(uiPath+"/", serveIndex)
	}

	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		mode := "passthrough"
		if src.VCRMode != nil {
			mode = src.VCRMode()
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":   "ok",
			"vcr_mode": mode,
		})
	})

	mux.HandleFunc("/api/traces", func(w http.ResponseWriter, r *http.Request) {
		limit := 100
		if q := r.URL.Query().Get("limit"); q != "" {
			if n, err := strconv.Atoi(q); err == nil && n > 0 && n <= 1000 {
				limit = n
			}
		}
		traces := []telemetry.TraceRecord{}
		if src.Traces != nil {
			traces = src.Traces.Recent(limit)
		}
		writeJSON(w, http.StatusOK, map[string]any{"traces": traces})
	})

	mux.HandleFunc("/api/budgets", func(w http.ResponseWriter, r *http.Request) {
		budgets := []budget.KeyBudgetSnapshot{}
		if src.Budgets != nil {
			budgets = src.Budgets.Snapshots()
		}
		writeJSON(w, http.StatusOK, map[string]any{"budgets": budgets})
	})

	mux.HandleFunc("/api/providers", func(w http.ResponseWriter, r *http.Request) {
		providers := []router.ProviderSnapshot{}
		if src.Router != nil {
			providers = src.Router.Snapshots()
		}
		writeJSON(w, http.StatusOK, map[string]any{"providers": providers})
	})

	mux.HandleFunc("/api/cassettes", func(w http.ResponseWriter, r *http.Request) {
		if src.Cassettes == nil {
			writeJSON(w, http.StatusOK, map[string]any{"cassettes": []vcr.CassetteSummary{}})
			return
		}
		list, err := src.Cassettes.List()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"cassettes": list})
	})

	mux.HandleFunc("/api/cassettes/", func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.URL.Path, "/api/cassettes/")
		if key == "" || src.Cassettes == nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "cassette not found"})
			return
		}
		c, err := src.Cassettes.Load(key)
		if err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, vcr.ErrCassetteNotFound) {
				status = http.StatusNotFound
			} else if errors.Is(err, vcr.ErrInvalidCassetteKey) {
				status = http.StatusBadRequest
			}
			writeJSON(w, status, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, c)
	})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
