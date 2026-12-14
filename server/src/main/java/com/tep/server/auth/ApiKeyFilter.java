package com.tep.server.auth;

import java.io.IOException;
import java.util.Optional;

import com.tep.server.auth.ApiKeyRepository.KeyInfo;

import jakarta.servlet.FilterChain;
import jakarta.servlet.ServletException;
import jakarta.servlet.http.HttpServletRequest;
import jakarta.servlet.http.HttpServletResponse;

import org.springframework.stereotype.Component;
import org.springframework.web.filter.OncePerRequestFilter;

/**
 * Authenticates /v1/** requests with "Authorization: Bearer tep_...". /v1/events needs an ingest key and
 * /v1/reports/** needs a read key; a valid key of the wrong scope gets 403. The raw key is never logged.
 */
@Component
public class ApiKeyFilter extends OncePerRequestFilter {

    public static final String PROJECT_ID_ATTR = "tep.projectId";
    private static final String BEARER = "Bearer ";

    private final ApiKeyRepository keys;

    public ApiKeyFilter(ApiKeyRepository keys) {
        this.keys = keys;
    }

    @Override
    protected boolean shouldNotFilter(HttpServletRequest request) {
        return !request.getRequestURI().startsWith("/v1/");
    }

    static String requiredScope(String path) {
        if (path.equals("/v1/events")) return ApiKeys.INGEST;
        if (path.startsWith("/v1/reports/")) return ApiKeys.READ;
        return null;
    }

    @Override
    protected void doFilterInternal(HttpServletRequest req, HttpServletResponse res, FilterChain chain)
            throws ServletException, IOException {
        String header = req.getHeader("Authorization");
        Optional<KeyInfo> key = header != null && header.startsWith(BEARER)
                ? keys.findActive(ApiKeys.hash(header.substring(BEARER.length()).trim()))
                : Optional.empty();
        if (key.isEmpty()) {
            reject(res, HttpServletResponse.SC_UNAUTHORIZED, "unauthorized");
            return;
        }
        String required = requiredScope(req.getRequestURI());
        if (required != null && !required.equals(key.get().scope())) {
            reject(res, HttpServletResponse.SC_FORBIDDEN, "this key's scope does not allow this endpoint");
            return;
        }
        req.setAttribute(PROJECT_ID_ATTR, key.get().projectId());
        chain.doFilter(req, res);
    }

    private static void reject(HttpServletResponse res, int status, String msg) throws IOException {
        res.setStatus(status);
        res.setContentType("application/json");
        res.getWriter().write("{\"error\":\"" + msg + "\"}");
    }
}
