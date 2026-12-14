package com.tep.server.dashboard;

import java.net.InetAddress;
import java.time.Duration;

import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.beans.factory.annotation.Value;
import org.springframework.boot.context.event.ApplicationReadyEvent;
import org.springframework.boot.web.server.Cookie.SameSite;
import org.springframework.boot.web.server.WebServerFactoryCustomizer;
import org.springframework.boot.web.embedded.tomcat.TomcatServletWebServerFactory;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;
import org.springframework.context.event.EventListener;

/**
 * The dashboard binds to localhost by default (server.address). Remote access is an explicit choice (TEP_BIND_ADDRESS);
 * the session cookie is then marked Secure and a warning is logged unless TLS is configured or declared.
 */
@Configuration
public class DashboardConfig {

    private static final Logger log = LoggerFactory.getLogger(DashboardConfig.class);

    private static boolean loopback(String address) {
        try {
            return address != null && InetAddress.getByName(address).isLoopbackAddress();
        } catch (Exception e) {
            return false;
        }
    }

    @Bean
    WebServerFactoryCustomizer<TomcatServletWebServerFactory> sessionCookie(
            @Value("${server.address:127.0.0.1}") String address,
            @Value("${tep.dashboard.session-timeout:8h}") Duration timeout) {
        return factory -> {
            var s = factory.getSession();
            s.setTimeout(timeout);
            s.getCookie().setName("TEP_SESSION");
            s.getCookie().setHttpOnly(true);
            s.getCookie().setSameSite(SameSite.STRICT);
            s.getCookie().setSecure(!loopback(address));
        };
    }

    @EventListener(ApplicationReadyEvent.class)
    void warnIfRemoteWithoutTls(ApplicationReadyEvent ev) {
        var env = ev.getApplicationContext().getEnvironment();
        String address = env.getProperty("server.address", "127.0.0.1");
        boolean tls = env.getProperty("server.ssl.enabled", Boolean.class, false)
                || env.getProperty("tep.dashboard.behind-tls", Boolean.class, false);
        if (!loopback(address) && !tls) {
            log.warn("The server is bound to a non-local address ({}) without TLS. The dashboard session cookie is marked "
                    + "Secure and will not work over plain HTTP. Put the server behind a TLS-terminating proxy and set "
                    + "tep.dashboard.behind-tls=true, or enable server.ssl.", address);
        }
    }
}
