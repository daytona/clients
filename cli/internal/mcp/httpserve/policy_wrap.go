// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"net/http"
	"strings"
)

// Wrap enforces Host and Origin policy before the authenticated handler.
// It retains the original ResponseWriter, including its streaming interfaces.
func (p *Policy) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, valid := policyHost(r.Host)
		authority, canonical := policyOrigin(p.publicScheme + "://" + r.Host)
		if !valid || !(policyLoopback(host) || host == p.listenHost ||
			p.publicHost != "" && canonical && authority == p.publicHost) {
			http.Error(w, "Host is not allowed", http.StatusForbidden)
			return
		}
		origins := r.Header.Values("Origin")
		if !p.public {
			if len(origins) != 0 {
				origin, valid := policyOrigin(r.Header.Get("Origin"))
				_, allowed := p.allowedOrigins[origin]
				if len(origins) != 1 || !valid || !allowed {
					http.Error(w, "Origin is not allowed", http.StatusForbidden)
					return
				}
			}
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Expose-Headers", "WWW-Authenticate")
		if r.Method == http.MethodOptions && len(origins) > 0 &&
			r.Header.Get("Access-Control-Request-Method") != "" {
			w.Header().Set("Access-Control-Allow-Methods", http.MethodPost)
			w.Header().Set("Access-Control-Allow-Headers",
				strings.Join(r.Header.Values("Access-Control-Request-Headers"), ", "))
			w.Header().Set("Access-Control-Max-Age", "7200")
			w.Header().Add("Vary", "Access-Control-Request-Headers")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}
