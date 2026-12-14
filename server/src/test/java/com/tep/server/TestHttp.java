package com.tep.server;

import java.net.CookieManager;
import java.net.URI;
import java.net.URLEncoder;
import java.net.http.HttpClient;
import java.net.http.HttpRequest;
import java.net.http.HttpResponse;
import java.nio.charset.StandardCharsets;
import java.util.List;
import java.util.Map;
import java.util.stream.Collectors;

/** Tiny HTTP client for integration tests: no redirects followed, optional cookie jar, exposes all headers. */
public class TestHttp {

    public record Resp(int status, HttpResponse<String> raw) {
        public String body() {
            return raw.body();
        }

        public String header(String name) {
            return raw.headers().firstValue(name).orElse(null);
        }

        public List<String> setCookies() {
            return raw.headers().allValues("set-cookie");
        }
    }

    private final HttpClient client;
    private final String base;

    public TestHttp(int port, boolean cookies) {
        HttpClient.Builder b = HttpClient.newBuilder().followRedirects(HttpClient.Redirect.NEVER);
        if (cookies) b.cookieHandler(new CookieManager());
        this.client = b.build();
        this.base = "http://127.0.0.1:" + port;
    }

    public Resp get(String path, String bearer) {
        HttpRequest.Builder r = HttpRequest.newBuilder(URI.create(base + path)).GET();
        if (bearer != null) r.header("Authorization", "Bearer " + bearer);
        return send(r.build());
    }

    public Resp postForm(String path, Map<String, String> form, Map<String, String> headers) {
        String body = form.entrySet().stream()
                .map(e -> URLEncoder.encode(e.getKey(), StandardCharsets.UTF_8) + "=" + URLEncoder.encode(e.getValue(), StandardCharsets.UTF_8))
                .collect(Collectors.joining("&"));
        HttpRequest.Builder r = HttpRequest.newBuilder(URI.create(base + path))
                .header("Content-Type", "application/x-www-form-urlencoded")
                .POST(HttpRequest.BodyPublishers.ofString(body));
        headers.forEach(r::header);
        return send(r.build());
    }

    public Resp postJson(String path, String json, String bearer) {
        HttpRequest.Builder r = HttpRequest.newBuilder(URI.create(base + path))
                .header("Content-Type", "application/json").POST(HttpRequest.BodyPublishers.ofString(json));
        if (bearer != null) r.header("Authorization", "Bearer " + bearer);
        return send(r.build());
    }

    private Resp send(HttpRequest req) {
        try {
            HttpResponse<String> res = client.send(req, HttpResponse.BodyHandlers.ofString());
            return new Resp(res.statusCode(), res);
        } catch (Exception e) {
            throw new IllegalStateException(e);
        }
    }
}
