package httpapi

import (
	"errors"
	"math"
	"net/http"

	"github.com/tesymate/tesymate-server/internal/accel"
	"github.com/tesymate/tesymate-server/internal/api"
)

// Timed acceleration runs (feature accel_runs).

func (s *Server) ListAccelRuns(w http.ResponseWriter, r *http.Request, carID api.CarId, params api.ListAccelRunsParams) {
	limit := 50
	if params.Limit != nil {
		limit = min(max(*params.Limit, 1), 200)
	}
	if !s.carExists(w, r, carID) {
		return
	}
	runs, err := s.Store.AccelRuns(r.Context(), carID, limit)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, api.AccelRunList{Items: runs})
}

func (s *Server) CreateAccelRun(w http.ResponseWriter, r *http.Request, carID api.CarId) {
	var in api.AccelRunInput
	if !canWrite(w, r) || !decodeBody(w, r, &in) || !s.carExists(w, r, carID) {
		return
	}
	run, err := s.Store.CreateAccelRun(r.Context(), carID, in)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, run)
}

func (s *Server) GetAccelRun(w http.ResponseWriter, r *http.Request, carID api.CarId, runID api.AccelRunId) {
	run, err := s.Store.AccelRun(r.Context(), carID, runID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, run)
}

func (s *Server) DeleteAccelRun(w http.ResponseWriter, r *http.Request, carID api.CarId, runID api.AccelRunId) {
	if !canWrite(w, r) {
		return
	}
	if err := s.Store.DeleteAccelRun(r.Context(), carID, runID); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- Live timer (feature accel_live): the server times runs from MQTT ----

func (s *Server) accelLive(w http.ResponseWriter) bool {
	if s.Accel == nil {
		problem(w, http.StatusNotImplemented, "live-disabled", "MQTT is disabled on this server")
		return false
	}
	return true
}

func (s *Server) GetAccelLive(w http.ResponseWriter, r *http.Request, carID api.CarId) {
	if !s.accelLive(w) || !s.carExists(w, r, carID) {
		return
	}
	writeJSON(w, http.StatusOK, s.Accel.State(carID))
}

func (s *Server) ArmAccelRun(w http.ResponseWriter, r *http.Request, carID api.CarId) {
	var in api.AccelArmInput
	if !s.accelLive(w) || !canWrite(w, r) || !decodeBody(w, r, &in) || !s.carExists(w, r, carID) {
		return
	}
	if math.IsNaN(in.TargetKmh) || in.TargetKmh <= 0 || in.TargetKmh > 400 {
		problem(w, http.StatusBadRequest, "bad-request", "target_kmh must be between 0 and 400")
		return
	}
	state, err := s.Accel.Arm(carID, in.TargetKmh)
	switch {
	case errors.Is(err, accel.ErrMoving):
		problem(w, http.StatusConflict, "car-moving", "the car must stand still to arm the timer")
	case errors.Is(err, accel.ErrNoLive):
		problem(w, http.StatusConflict, "no-live-data", "no live data from TeslaMate for this car yet")
	case err != nil:
		s.fail(w, r, err)
	default:
		writeJSON(w, http.StatusOK, state)
	}
}

func (s *Server) CancelAccelRun(w http.ResponseWriter, r *http.Request, carID api.CarId) {
	if !s.accelLive(w) || !canWrite(w, r) {
		return
	}
	s.Accel.Cancel(carID)
	w.WriteHeader(http.StatusNoContent)
}
