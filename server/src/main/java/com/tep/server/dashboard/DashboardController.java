package com.tep.server.dashboard;

import java.security.MessageDigest;
import java.security.SecureRandom;
import java.nio.charset.StandardCharsets;
import java.time.Clock;
import java.time.Duration;
import java.time.Instant;
import java.time.LocalDate;
import java.util.Base64;

import com.tep.server.auth.ApiKeyRepository;
import com.tep.server.auth.ApiKeys;
import com.tep.server.reporting.ReportingService;
import com.tep.server.reporting.ReportingService.InvalidRangeException;

import jakarta.servlet.http.Cookie;
import jakarta.servlet.http.HttpServletRequest;
import jakarta.servlet.http.HttpServletResponse;
import jakarta.servlet.http.HttpSession;

import org.springframework.beans.factory.annotation.Value;
import org.springframework.format.annotation.DateTimeFormat;
import org.springframework.http.HttpHeaders;
import org.springframework.http.ResponseCookie;
import org.springframework.http.HttpStatus;
import org.springframework.stereotype.Controller;
import org.springframework.ui.Model;
import org.springframework.web.bind.annotation.ExceptionHandler;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestParam;
import org.springframework.web.method.annotation.MethodArgumentTypeMismatchException;
import org.springframework.web.servlet.view.RedirectView;

/**
 * Server-rendered dashboard. Sign-in takes a READ key in a POST body (never in a URL), creates an HttpOnly,
 * SameSite=Strict session bound to one project, and re-checks on every request that the key is still active.
 * Sign-in and logout POSTs are CSRF-protected; failed sign-ins are rate limited. Ingest keys cannot sign in.
 */
@Controller
public class DashboardController {

    private static final String S_PROJECT = "tep.project", S_KEYHASH = "tep.keyHash", S_LOGIN_AT = "tep.loginAt", S_CSRF = "tep.csrf";
    private static final String LOGIN_CSRF_COOKIE = "TEP_CSRF";
    private static final SecureRandom RANDOM = new SecureRandom();

    private final ApiKeyRepository keys;
    private final ReportingService reports;
    private final LoginRateLimiter limiter;
    private final ClientAddressResolver clients;
    private final Clock clock;
    private final Duration sessionTimeout;
    private final boolean secureCookies;

    public DashboardController(ApiKeyRepository keys, ReportingService reports, LoginRateLimiter limiter, ClientAddressResolver clients, Clock clock,
                               @Value("${tep.dashboard.session-timeout:8h}") Duration sessionTimeout,
                               @Value("${server.address:127.0.0.1}") String address) {
        this.keys = keys;
        this.reports = reports;
        this.limiter = limiter;
        this.clients = clients;
        this.clock = clock;
        this.sessionTimeout = sessionTimeout;
        boolean loopback;
        try {
            loopback = java.net.InetAddress.getByName(address).isLoopbackAddress();
        } catch (Exception e) {
            loopback = false;
        }
        this.secureCookies = !loopback;
    }

    /** 303 See Other, the correct redirect after a POST (and fine for GET). */
    private static RedirectView see(String url) {
        return new RedirectView(url, true, false, false);
    }

    static String newToken() {
        byte[] b = new byte[32];
        RANDOM.nextBytes(b);
        return Base64.getUrlEncoder().withoutPadding().encodeToString(b);
    }

    private static boolean same(String a, String b) {
        return a != null && b != null && MessageDigest.isEqual(a.getBytes(StandardCharsets.UTF_8), b.getBytes(StandardCharsets.UTF_8));
    }

    /** The signed-in project, or null if there is no valid session (missing, expired, or the key was revoked). */
    private Long authenticated(HttpServletRequest req) {
        HttpSession s = req.getSession(false);
        if (s == null) return null;
        Long project = (Long) s.getAttribute(S_PROJECT);
        Instant at = (Instant) s.getAttribute(S_LOGIN_AT);
        String hash = (String) s.getAttribute(S_KEYHASH);
        boolean valid = project != null && at != null && hash != null && !clock.instant().isAfter(at.plus(sessionTimeout))
                && keys.findActive(hash).filter(k -> ApiKeys.READ.equals(k.scope()) && k.projectId() == project).isPresent();
        if (!valid) {
            s.invalidate();
            return null;
        }
        return project;
    }

    private String loginPage(Model model, HttpServletResponse res, String error, int status) {
        String csrf = newToken();
        res.addHeader(HttpHeaders.SET_COOKIE, ResponseCookie.from(LOGIN_CSRF_COOKIE, csrf).httpOnly(true).secure(secureCookies)
                .sameSite("Strict").path("/dashboard").maxAge(Duration.ofHours(1)).build().toString());
        model.addAttribute("csrf", csrf);
        model.addAttribute("error", error);
        res.setStatus(status);
        return "login";
    }

    @GetMapping("/dashboard/login")
    public Object loginForm(HttpServletRequest req, HttpServletResponse res, Model model) {
        if (authenticated(req) != null) return see("/dashboard");
        return loginPage(model, res, null, 200);
    }

    @PostMapping("/dashboard/login")
    public Object login(HttpServletRequest req, HttpServletResponse res, Model model,
                        @RequestParam(name = "key", required = false, defaultValue = "") String key,
                        @RequestParam(name = "_csrf", required = false, defaultValue = "") String csrf) {
        String client = clients.resolve(req.getRemoteAddr(), req.getHeader("X-Forwarded-For"));
        if (limiter.blocked(client)) {
            return loginPage(model, res, "Too many failed sign-ins. Try again later.", HttpStatus.TOO_MANY_REQUESTS.value());
        }
        String cookie = null;
        if (req.getCookies() != null) {
            for (Cookie c : req.getCookies()) if (LOGIN_CSRF_COOKIE.equals(c.getName())) cookie = c.getValue();
        }
        if (csrf.isEmpty() || !same(cookie, csrf)) {
            return loginPage(model, res, "Your sign-in form expired. Please try again.", HttpStatus.FORBIDDEN.value());
        }
        String trimmed = key.trim();
        String hash = trimmed.isEmpty() || trimmed.length() > 256 ? null : ApiKeys.hash(trimmed);
        var info = hash == null ? java.util.Optional.<ApiKeyRepository.KeyInfo>empty() : keys.findActive(hash);
        if (info.isEmpty() || !ApiKeys.READ.equals(info.get().scope())) {
            limiter.recordFailure(client);
            return loginPage(model, res, "Invalid key. Use a read key (ingest keys cannot open the dashboard).", HttpStatus.UNAUTHORIZED.value());
        }
        HttpSession old = req.getSession(false);
        if (old != null) old.invalidate();
        HttpSession s = req.getSession(true);
        s.setAttribute(S_PROJECT, info.get().projectId());
        s.setAttribute(S_KEYHASH, hash);
        s.setAttribute(S_LOGIN_AT, clock.instant());
        s.setAttribute(S_CSRF, newToken());
        return see("/dashboard");
    }

    @PostMapping("/dashboard/logout")
    public Object logout(HttpServletRequest req, @RequestParam(name = "_csrf", required = false, defaultValue = "") String csrf,
                         HttpServletResponse res) {
        HttpSession s = req.getSession(false);
        if (s != null) {
            if (!same((String) s.getAttribute(S_CSRF), csrf)) {
                res.setStatus(HttpStatus.FORBIDDEN.value());
                return "error";
            }
            s.invalidate();
        }
        return see("/dashboard/login");
    }

    @GetMapping("/dashboard")
    public Object dashboard(HttpServletRequest req, Model model,
                            @RequestParam(required = false) @DateTimeFormat(iso = DateTimeFormat.ISO.DATE) LocalDate from,
                            @RequestParam(required = false) @DateTimeFormat(iso = DateTimeFormat.ISO.DATE) LocalDate to) {
        Long project = authenticated(req);
        if (project == null) return see("/dashboard/login");
        var range = reports.range(from, to);
        model.addAttribute("d", DashboardView.of(reports.dashboard(project, range)));
        model.addAttribute("csrf", req.getSession(false).getAttribute(S_CSRF));
        return "dashboard";
    }

    @ExceptionHandler(InvalidRangeException.class)
    public String badRange(InvalidRangeException e, Model model, HttpServletResponse res) {
        res.setStatus(HttpStatus.BAD_REQUEST.value());
        model.addAttribute("message", e.getMessage());
        return "error";
    }

    @ExceptionHandler({ReportingService.BusyException.class, org.springframework.dao.QueryTimeoutException.class})
    public String busy(Exception e, Model model, HttpServletResponse res) {
        res.setStatus(HttpStatus.SERVICE_UNAVAILABLE.value());
        res.setHeader(HttpHeaders.RETRY_AFTER, "10");
        model.addAttribute("message", e instanceof ReportingService.BusyException
                ? "The dashboard is busy, retry in a few seconds."
                : "The dashboard query took too long, retry in a few seconds or choose a shorter date range.");
        return "error";
    }

    @ExceptionHandler(MethodArgumentTypeMismatchException.class)
    public String badParam(Model model, HttpServletResponse res) {
        res.setStatus(HttpStatus.BAD_REQUEST.value());
        model.addAttribute("message", "from/to must be dates in YYYY-MM-DD format");
        return "error";
    }
}
