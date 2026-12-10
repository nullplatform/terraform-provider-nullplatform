package fakeplatform

import "net/http"

// Accounts as the API keeps them: a create ignores the status it is sent and
// every account starts active, with empty settings; a PATCH changes the
// status; a DELETE is a soft delete answered 200 with the account, which stays
// readable as status "deleted".

// RegisterAccounts mounts /account with numeric ids.
func RegisterAccounts(s *Server) {
	s.RegisterWith("account", "account", Options{NumericIDs: true}, Hooks{
		OnCreate: func(_ *Server, item Item) *Refusal {
			item["status"] = "active"
			if _, set := item["settings"]; !set {
				item["settings"] = map[string]any{}
			}
			return nil
		},
		OnRequest: func(s *Server, method string, segments []string, _ []byte) *Answer {
			if method != http.MethodDelete || len(segments) != 1 {
				return nil
			}
			item, ok := s.collections["account"].items[segments[0]]
			if !ok {
				return nil
			}
			item["status"] = "deleted"
			s.Deletes++
			return &Answer{Status: http.StatusOK, Body: item}
		},
	})
}
