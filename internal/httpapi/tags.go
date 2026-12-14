package httpapi

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/tesymate/tesymate-server/internal/api"
	"github.com/tesymate/tesymate-server/internal/auth"
	"github.com/tesymate/tesymate-server/internal/store"
)

// canWrite answers 403 when the calling key lacks the 'write' scope.
func canWrite(w http.ResponseWriter, r *http.Request) bool {
	if k, _ := auth.FromContext(r.Context()); !k.Has(auth.ScopeWrite) {
		problem(w, http.StatusForbidden, "forbidden", "this API key lacks the 'write' scope")
		return false
	}
	return true
}

// decodeBody reads a JSON body. Unknown fields are ignored on purpose: a newer app may send
// fields this server does not know yet (see the compatibility rule in AGENTS.md).
func decodeBody(w http.ResponseWriter, r *http.Request, v any) bool {
	err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(v)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", "invalid JSON body: "+err.Error())
		return false
	}
	return true
}

// applyRules tags records that finished since the last request. A failure is logged and does not
// fail the read: tags are an addition to the data, not a condition for showing it.
func (s *Server) applyRules(r *http.Request, carID int32) {
	if err := s.Store.ApplyTagRules(r.Context(), carID); err != nil {
		s.Log.WarnContext(r.Context(), "applying tag rules failed", "car", carID, "err", err)
	}
}

func (s *Server) ListTags(w http.ResponseWriter, r *http.Request, carID api.CarId) {
	if !s.carExists(w, r, carID) {
		return
	}
	s.applyRules(r, carID)
	tags, err := s.Store.Tags(r.Context(), carID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, api.TagList{Items: tags})
}

func (s *Server) CreateTag(w http.ResponseWriter, r *http.Request, carID api.CarId) {
	var in api.TagInput
	if !canWrite(w, r) || !decodeBody(w, r, &in) || !s.carExists(w, r, carID) {
		return
	}
	t, err := s.Store.CreateTag(r.Context(), carID, in)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, t)
}

func (s *Server) UpdateTag(w http.ResponseWriter, r *http.Request, carID api.CarId, tagID api.TagId) {
	var in api.TagUpdate
	if !canWrite(w, r) || !decodeBody(w, r, &in) {
		return
	}
	t, err := s.Store.UpdateTag(r.Context(), carID, tagID, in)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func (s *Server) DeleteTag(w http.ResponseWriter, r *http.Request, carID api.CarId, tagID api.TagId) {
	if !canWrite(w, r) {
		return
	}
	if err := s.Store.DeleteTag(r.Context(), carID, tagID); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) GetTagSummary(w http.ResponseWriter, r *http.Request, carID api.CarId, tagID api.TagId) {
	s.applyRules(r, carID)
	sum, err := s.Store.TagSummary(r.Context(), carID, tagID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, sum)
}

func (s *Server) ApplyTag(w http.ResponseWriter, r *http.Request, carID api.CarId, tagID api.TagId) {
	var in api.TagApply
	if !canWrite(w, r) || !decodeBody(w, r, &in) {
		return
	}
	rng, err := store.OpenRange(&in.From, &in.To)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return
	}
	var kinds []string
	if in.Kinds != nil {
		for _, k := range *in.Kinds {
			kinds = append(kinds, string(k))
		}
	}
	n, err := s.Store.ApplyTag(r.Context(), carID, tagID, rng, kinds)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, api.TagApplyResult{Tagged: n})
}

func (s *Server) ListTagRules(w http.ResponseWriter, r *http.Request, carID api.CarId) {
	if !s.carExists(w, r, carID) {
		return
	}
	rules, err := s.Store.TagRules(r.Context(), carID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, api.TagRuleList{Items: rules})
}

func (s *Server) CreateTagRule(w http.ResponseWriter, r *http.Request, carID api.CarId) {
	var in api.TagRuleInput
	if !canWrite(w, r) || !decodeBody(w, r, &in) || !s.carExists(w, r, carID) {
		return
	}
	rule, err := s.Store.CreateTagRule(r.Context(), carID, in)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, rule)
}

func (s *Server) UpdateTagRule(w http.ResponseWriter, r *http.Request, carID api.CarId, ruleID int32) {
	var in api.TagRuleUpdate
	if !canWrite(w, r) || !decodeBody(w, r, &in) {
		return
	}
	rule, err := s.Store.UpdateTagRule(r.Context(), carID, ruleID, in.Enabled)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, rule)
}

func (s *Server) DeleteTagRule(w http.ResponseWriter, r *http.Request, carID api.CarId, ruleID int32) {
	if !canWrite(w, r) {
		return
	}
	if err := s.Store.DeleteTagRule(r.Context(), carID, ruleID); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) SetItemTags(w http.ResponseWriter, r *http.Request, carID api.CarId, kind api.ItemKind, itemID api.ItemId) {
	var in api.ItemTagsInput
	if !canWrite(w, r) || !decodeBody(w, r, &in) {
		return
	}
	a, err := s.Store.SetItemTags(r.Context(), carID, string(kind), itemID, in.TagIds)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, a)
}

func (s *Server) SetItemNote(w http.ResponseWriter, r *http.Request, carID api.CarId, kind api.ItemKind, itemID api.ItemId) {
	var in api.ItemNoteInput
	if !canWrite(w, r) || !decodeBody(w, r, &in) {
		return
	}
	a, err := s.Store.SetItemNote(r.Context(), carID, string(kind), itemID, in.Note)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, a)
}

// tagFilter parses the tags/untagged query parameters, answering 400 when they are invalid.
func tagFilter(w http.ResponseWriter, tags *string, untagged *bool) (store.TagFilter, bool) {
	f, err := store.ParseTagFilter(tags, untagged)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return f, false
	}
	return f, true
}
