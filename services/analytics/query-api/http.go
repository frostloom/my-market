package queryapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

// HTTPHandler serves GET /v1/metrics/{metric}?from=RFC3339&to=RFC3339&dimensions=a,b.
//
// The metric is a path segment looked up in the catalogue, so a name carrying
// SQL is simply not found. `from` and `to` are parsed as RFC3339 instants;
// each dimension is validated against the metric's declared set and the SQL is
// generated only from that catalogue projection.
func HTTPHandler(api *API) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		if r.URL.Path == "/v1/metrics" || r.URL.Path == "/v1/metrics/" {
			writeJSON(w, http.StatusOK, map[string]any{"metrics": CatalogMetadata()})
			return
		}
		metric := strings.TrimPrefix(r.URL.Path, "/v1/metrics/")
		if metric == "" || metric == r.URL.Path {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown metric"})
			return
		}
		from, err := time.Parse(time.RFC3339, r.URL.Query().Get("from"))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "from must be an RFC3339 instant"})
			return
		}
		to, err := time.Parse(time.RFC3339, r.URL.Query().Get("to"))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "to must be an RFC3339 instant"})
			return
		}
		var dimensions []string
		if raw := r.URL.Query().Get("dimensions"); raw != "" {
			dimensions = strings.Split(raw, ",")
		}

		includeSample := r.URL.Query().Get("sample_count") == "1" ||
			strings.EqualFold(r.URL.Query().Get("sample_count"), "true")
		result, err := api.Query(r.Context(), Request{
			Metric: metric, From: from, To: to, Dimensions: dimensions,
			Granularity:        r.URL.Query().Get("granularity"),
			IncludeSampleCount: includeSample,
		})
		switch {
		case err == nil:
			writeJSON(w, http.StatusOK, result)
		case isUnknownMetric(err):
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown metric"})
		case isUnknownDimension(err):
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "undeclared dimension"})
		case errors.Is(err, ErrDimensionsNotSupported):
			// Fail-closed guard for a metric definition without a grouped
			// projection: the request is valid, the projection is absent.
			writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "dimensioned queries are not implemented for this metric"})
		case isInvalidRange(err):
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "the window must be a non-empty range"})
		case errors.Is(err, ErrInvalidGranularity):
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "granularity must be day or hour and the range must fit 400 buckets"})
		default:
			// A backend failure is a 503: the request was valid, the answer is
			// not available. Echoing the driver error would leak schema details.
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "analytics is unavailable"})
		}
	})
}

func isUnknownMetric(err error) bool    { return errors.Is(err, ErrUnknownMetric) }
func isUnknownDimension(err error) bool { return errors.Is(err, ErrUnknownDimension) }
func isInvalidRange(err error) bool     { return errors.Is(err, ErrInvalidRange) }

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
