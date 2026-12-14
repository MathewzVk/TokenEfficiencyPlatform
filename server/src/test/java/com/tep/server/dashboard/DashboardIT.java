package com.tep.server.dashboard;

import static com.tep.server.TestData.ev;
import static org.assertj.core.api.Assertions.assertThat;

import java.nio.file.Files;
import java.nio.file.Path;
import java.time.Clock;
import java.time.Duration;
import java.time.Instant;
import java.time.ZoneId;
import java.util.Map;
import java.util.regex.Matcher;
import java.util.regex.Pattern;
import java.util.stream.Stream;

import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.test.context.TestConfiguration;
import org.springframework.boot.test.web.server.LocalServerPort;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Import;
import org.springframework.context.annotation.Primary;

import com.tep.server.IntegrationTestBase;
import com.tep.server.TestData;
import com.tep.server.TestHttp;
import com.tep.server.TestHttp.Resp;
import com.tep.server.auth.ApiKeyRepository;
import com.tep.server.auth.ApiKeys;
import com.tep.server.auth.ProjectRepository;

@Import(DashboardIT.ClockConfig.class)
class DashboardIT extends IntegrationTestBase {

    /** A clock the tests can move forward to exercise session expiry. */
    static class MutableClock extends Clock {
        volatile Instant now = Instant.now();

        @Override public ZoneId getZone() { return ZoneId.of("UTC"); }
        @Override public Clock withZone(ZoneId zone) { return this; }
        @Override public Instant instant() { return now; }
    }

    @TestConfiguration
    static class ClockConfig {
        @Bean @Primary MutableClock testClock() { return new MutableClock(); }
    }

    @LocalServerPort int port;
    @Autowired ProjectRepository projects;
    @Autowired ApiKeyRepository apiKeys;
    @Autowired MutableClock clock;

    TestData data;
    long pA, pB;
    String readA, ingestA;

    @BeforeEach
    void seed() {
        clock.now = Instant.now();
        data = new TestData(jdbc, projects, apiKeys);
        pA = data.project("A");
        pB = data.project("B");
        readA = data.key(pA, ApiKeys.READ);
        ingestA = data.key(pA, ApiKeys.INGEST);
        String today = clock.now.toString();
        data.insert(ev(pA).user("alice-dev").source("claude-code").tokens(1000L, 1000L, 400L, 100L).cost("1.5000", "1.5000").at(today));
        data.insert(ev(pA).model("openai", "gpt-x").user("bob-dev").source("sdk").tokens(1500L, 1000L, 0L, 100L).cost("2.0000", "3.0000").technique("tool-output-compression").at(today));
        data.insert(ev(pA).user("alice-dev").source("claude-code").flags("usage_unavailable").at(today));
        data.insert(ev(pB).user("other-project-dev").source("other-src").tokens(100L, 100L, 0L, 1L).cost("77.7777", "77.7777").at(today));
    }

    private static final Pattern CSRF_INPUT = Pattern.compile("name=\"_csrf\" value=\"([^\"]+)\"");

    /** Loads the sign-in form and returns the CSRF token (its cookie lives in the client's jar). */
    private String csrf(TestHttp http) {
        Resp form = http.get("/dashboard/login", null);
        assertThat(form.status()).isEqualTo(200);
        Matcher m = CSRF_INPUT.matcher(form.body());
        assertThat(m.find()).isTrue();
        return m.group(1);
    }

    private Resp login(TestHttp http, String key) {
        return http.postForm("/dashboard/login", Map.of("key", key, "_csrf", csrf(http)), Map.of());
    }

    private TestHttp signedIn() {
        TestHttp http = new TestHttp(port, true);
        Resp r = login(http, readA);
        assertThat(r.status()).isEqualTo(303);
        return http;
    }

    @Test
    void unauthenticatedDashboardRedirectsToSignIn() {
        Resp r = new TestHttp(port, true).get("/dashboard", null);
        assertThat(r.status()).isEqualTo(303);
        assertThat(r.header("location")).endsWith("/dashboard/login");
    }

    @Test
    void readKeySignsInAndSeesOnlyItsProjectsNumbers() {
        TestHttp http = signedIn();
        Resp d = http.get("/dashboard", null);
        assertThat(d.status()).isEqualTo(200);
        String html = d.body();
        assertThat(html).contains("$3.5000");                 // spend 1.5 + 2.0 (NULL-cost event excluded)
        assertThat(html).contains("$1.0000");                 // dollars saved 3.0 - 2.0
        assertThat(html).contains("alice-dev").contains("bob-dev").contains("claude-code").contains("openai/gpt-x");
        assertThat(html).doesNotContain("other-project-dev").doesNotContain("77.7777");
        assertThat(html).contains("UTC").contains("Available after M4");
        assertThat(html).contains("Usage unavailable");
    }

    @Test
    void ingestKeyCannotOpenTheDashboard() {
        TestHttp http = new TestHttp(port, true);
        Resp r = login(http, ingestA);
        assertThat(r.status()).isEqualTo(401);
        assertThat(http.get("/dashboard", null).status()).isEqualTo(303);
    }

    @Test
    void signInRequiresValidCsrfToken() {
        TestHttp http = new TestHttp(port, true);
        csrf(http); // sets the cookie
        assertThat(http.postForm("/dashboard/login", Map.of("key", readA, "_csrf", "forged"), Map.of()).status()).isEqualTo(403);
        assertThat(http.postForm("/dashboard/login", Map.of("key", readA), Map.of()).status()).isEqualTo(403);
        // no cookie at all (a cross-site POST would not carry it): rejected even with a token in the body
        assertThat(new TestHttp(port, false).postForm("/dashboard/login", Map.of("key", readA, "_csrf", "x"), Map.of()).status()).isEqualTo(403);
    }

    @Test
    void sessionCookieIsHttpOnlySameSiteStrictAndNotSecureOnLocalhost() {
        TestHttp http = new TestHttp(port, false);
        Resp form = http.get("/dashboard/login", null);
        String csrfCookie = form.setCookies().get(0);
        assertThat(csrfCookie).contains("HttpOnly").contains("SameSite=Strict").doesNotContain("Secure");
        String token = csrfCookie.substring(csrfCookie.indexOf('=') + 1, csrfCookie.indexOf(';'));
        Matcher m = CSRF_INPUT.matcher(form.body());
        assertThat(m.find()).isTrue();
        Resp r = http.postForm("/dashboard/login", Map.of("key", readA, "_csrf", m.group(1)), Map.of("Cookie", "TEP_CSRF=" + token));
        assertThat(r.status()).isEqualTo(303);
        String session = r.setCookies().stream().filter(c -> c.startsWith("TEP_SESSION=")).findFirst().orElseThrow();
        assertThat(session).contains("HttpOnly").contains("SameSite=Strict").contains("Path=/").doesNotContain("Secure");
    }

    @Test
    void keyNeverAppearsInUrlsOrPages() {
        TestHttp http = new TestHttp(port, true);
        Resp bad = login(http, "tepr_super-secret-wrong-key");
        assertThat(bad.body()).doesNotContain("tepr_super-secret-wrong-key");
        Resp ok = login(http, readA);
        assertThat(ok.header("location")).doesNotContain(readA);
        assertThat(http.get("/dashboard", null).body()).doesNotContain(readA);
    }

    @Test
    void failedSignInsAreRateLimited() {
        TestHttp http = new TestHttp(port, true);
        for (int i = 0; i < 5; i++) {
            assertThat(login(http, "tepr_wrong" + i).status()).isEqualTo(401);
        }
        Resp blocked = login(http, readA); // even the right key is refused while blocked
        assertThat(blocked.status()).isEqualTo(429);
        // the window passes
        clock.now = clock.now.plus(Duration.ofMinutes(16));
        assertThat(login(http, readA).status()).isEqualTo(303);
    }

    @Test
    void spoofedForwardedForDoesNotEscapeTheSignInRateLimit() {
        TestHttp http = new TestHttp(port, true);
        for (int i = 0; i < 5; i++) {
            Resp r = http.postForm("/dashboard/login", Map.of("key", "tepr_wrong" + i, "_csrf", csrf(http)),
                    Map.of("X-Forwarded-For", "9.9.9." + i)); // a fresh fake client address every time
            assertThat(r.status()).isEqualTo(401);
        }
        Resp blocked = http.postForm("/dashboard/login", Map.of("key", readA, "_csrf", csrf(http)), Map.of("X-Forwarded-For", "8.8.8.8"));
        assertThat(blocked.status()).isEqualTo(429);
    }

    @Test
    void dashboardResultsAreCachedBrieflyPerProjectAndRange() {
        TestHttp http = signedIn();
        String first = http.get("/dashboard", null).body();
        assertThat(first).doesNotContain("late-arriving-dev");
        data.insert(ev(pA).user("late-arriving-dev").tokens(10L, 10L, 0L, 1L).cost("0.01", "0.01").at(clock.now.toString()));
        assertThat(http.get("/dashboard", null).body()).as("served from the 30s cache").doesNotContain("late-arriving-dev");
        // a different range is a different cache key
        assertThat(http.get("/dashboard?from=" + java.time.LocalDate.now(java.time.ZoneOffset.UTC).minusDays(2) + "&to="
                + java.time.LocalDate.now(java.time.ZoneOffset.UTC), null).body()).contains("late-arriving-dev");
        clock.now = clock.now.plus(Duration.ofSeconds(31));
        assertThat(http.get("/dashboard", null).body()).as("cache expired").contains("late-arriving-dev");
    }

    @Test
    void interruptedStreamFiguresAreLabelledLowerBoundOnTheDashboard() {
        data.insert(ev(pA).user("int-dev").tokens(500L, 500L, 0L, null).cost("0.0015", "0.0015")
                .flags("stream_interrupted", "approximate_cost").at(clock.now.toString()));
        data.insert(ev(pA).tokens(10L, 10L, 0L, 1L).cost("1", "1").flags("pricing_tier_unmodeled", "approximate_cost").at(clock.now.toString()));
        String html = signedIn().get("/dashboard", null).body();
        assertThat(html).contains("Spend (lower bound)").contains("LOWER BOUND").contains("&ge; ");
        assertThat(html).contains("Pricing tier unmodeled");
    }

    @Test
    void logoutRequiresCsrfAndEndsTheSession() {
        TestHttp http = signedIn();
        String csrf = CSRF_INPUT.matcher(http.get("/dashboard", null).body()).results().findFirst().orElseThrow().group(1);
        assertThat(http.postForm("/dashboard/logout", Map.of("_csrf", "forged"), Map.of()).status()).isEqualTo(403);
        assertThat(http.get("/dashboard", null).status()).isEqualTo(200); // still signed in
        assertThat(http.postForm("/dashboard/logout", Map.of("_csrf", csrf), Map.of()).status()).isEqualTo(303);
        assertThat(http.get("/dashboard", null).status()).isEqualTo(303);
    }

    @Test
    void sessionExpiresAfterTheConfiguredTimeout() {
        TestHttp http = signedIn(); // default timeout 8h
        clock.now = clock.now.plus(Duration.ofHours(7));
        assertThat(http.get("/dashboard", null).status()).isEqualTo(200);
        clock.now = clock.now.plus(Duration.ofHours(2));
        assertThat(http.get("/dashboard", null).status()).isEqualTo(303);
    }

    @Test
    void revokingTheKeyEndsExistingSessions() {
        TestHttp http = signedIn();
        jdbc.update("UPDATE api_keys SET revoked_at = now() WHERE key_hash = ?", ApiKeys.hash(readA));
        assertThat(http.get("/dashboard", null).status()).isEqualTo(303);
    }

    @Test
    void dashboardWorksWithoutAnyExternalResources() {
        TestHttp http = signedIn();
        Resp d = http.get("/dashboard", null);
        String csp = d.header("content-security-policy");
        assertThat(csp).contains("default-src 'self'").contains("script-src 'none'").doesNotContain("http");
        assertThat(d.header("cache-control")).contains("no-store");
        // no absolute URLs, scripts, inline styles or event handlers: nothing is fetched from the network
        assertThat(d.body()).doesNotContain("http://").doesNotContain("https://").doesNotContain("<script")
                .doesNotContain("style=\"").doesNotContainPattern("\\son[a-z]+=");
        // the stylesheet is served same-origin
        Resp css = http.get("/dashboard.css", null);
        assertThat(css.status()).isEqualTo(200);
        assertThat(css.body()).doesNotContain("@import").doesNotContain("url(http");
    }

    @Test
    void templatesNeverUseUnescapedOutput() throws Exception {
        try (Stream<Path> files = Files.list(Path.of("src/main/resources/templates"))) {
            for (Path f : (Iterable<Path>) files::iterator) {
                assertThat(Files.readString(f)).as(f.toString()).doesNotContain("utext").doesNotContain("<script");
            }
        }
    }

    @Test
    void userSuppliedValuesAreHtmlEscaped() {
        data.insert(ev(pA).user("<img src=x onerror=alert(1)>").source("<b>x</b>").tokens(10L, 10L, 0L, 1L).cost("0.01", "0.01").at(clock.now.toString()));
        String html = signedIn().get("/dashboard", null).body();
        assertThat(html).doesNotContain("<img src=x").doesNotContain("<b>x</b>");
        assertThat(html).contains("&lt;img src=x onerror=alert(1)&gt;");
    }

    @Test
    void invalidRangesShowAnErrorPage() {
        TestHttp http = signedIn();
        assertThat(http.get("/dashboard?from=2020-01-01&to=2025-01-01", null).status()).isEqualTo(400);
        assertThat(http.get("/dashboard?from=garbage", null).status()).isEqualTo(400);
        assertThat(http.get("/dashboard?from=2020-01-01&to=2020-01-31", null).status()).isEqualTo(200);
    }

    @Autowired org.springframework.boot.autoconfigure.web.ServerProperties serverProperties;

    @Test
    void bindsToLocalhostByDefault() {
        // Remote access is an explicit choice (TEP_BIND_ADDRESS).
        assertThat(serverProperties.getAddress()).isNotNull();
        assertThat(serverProperties.getAddress().isLoopbackAddress()).isTrue();
    }
}
