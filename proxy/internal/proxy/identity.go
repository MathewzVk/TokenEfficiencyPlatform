package proxy

import (
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

type identity struct {
	user     string
	source   string
	project  *int64
	tags     map[string]string
	warnings []string
}

const (
	maxUserTags     = 10
	maxTagValueLen  = 100
	tagHeaderPrefix = "x-tep-tag-"
)

var tagKeyRe = regexp.MustCompile(`^[a-z0-9_]{1,40}$`)

// reservedTags are set by the proxy itself; a user tag with one of these names is dropped.
var reservedTags = map[string]bool{
	"status": true, "stream": true, "ttfb_ms": true, "usage_unavailable_reason": true,
	"openai_cache_write_tokens": true, "ua": true, "service_tier": true,
}

// identityFrom resolves attribution for one request. For user, project and source the order is: X-TEP-* header,
// then config/env, then (user only) the OS username. Values are stored as given; only user_id_mode=hash alters the user.
//
// X-TEP-Tag-<name> headers become tags: the name is lowercased and "-" becomes "_" (so X-TEP-Tag-Customer-Id is
// tags.customer_id). Go does not preserve header order, so when two headers map to the same key the one whose header
// name sorts last wins, deterministically, and a warning is recorded. Tags that collide with reserved proxy keys are
// dropped with a warning. Warnings contain only key names, never values.
func (p *Proxy) identityFrom(h http.Header) identity {
	id := identity{tags: map[string]string{}}
	user := strings.TrimSpace(h.Get("X-TEP-User"))
	if user == "" {
		user = p.userID
	}
	id.user = p.cfg.ApplyUserIDMode(user)

	id.source = strings.TrimSpace(h.Get("X-TEP-Source"))
	if id.source == "" {
		id.source = p.cfg.Source
	}

	if v := strings.TrimSpace(h.Get("X-TEP-Project")); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			id.project = &n
		}
	}
	if id.project == nil && p.cfg.ProjectID > 0 {
		n := p.cfg.ProjectID
		id.project = &n
	}

	names := make([]string, 0, len(h))
	for k := range h {
		if strings.HasPrefix(strings.ToLower(k), tagHeaderPrefix) {
			names = append(names, strings.ToLower(k))
		}
	}
	sort.Strings(names)
	canon := map[string]string{} // lowercased name -> original header key
	for k := range h {
		canon[strings.ToLower(k)] = k
	}
	for _, name := range names {
		vals := h[canon[name]]
		key := strings.ReplaceAll(name[len(tagHeaderPrefix):], "-", "_")
		val := ""
		if len(vals) > 0 {
			val = strings.TrimSpace(vals[0])
		}
		switch {
		case val == "":
			continue
		case !tagKeyRe.MatchString(key):
			id.warnings = append(id.warnings, "invalid_tag_key")
			continue
		case reservedTags[key]:
			id.warnings = append(id.warnings, "reserved_tag_dropped:"+key)
			continue
		}
		if len(val) > maxTagValueLen {
			val = val[:maxTagValueLen]
		}
		if _, dup := id.tags[key]; dup {
			id.warnings = append(id.warnings, "duplicate_tag_key:"+key)
		} else if len(id.tags) >= maxUserTags {
			id.warnings = append(id.warnings, "tag_limit_reached")
			continue
		}
		id.tags[key] = val
	}
	return id
}
