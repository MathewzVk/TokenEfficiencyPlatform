package com.tep.server.dashboard;

import static org.assertj.core.api.Assertions.assertThat;
import static org.assertj.core.api.Assertions.assertThatThrownBy;

import org.junit.jupiter.api.Test;

class ClientAddressResolverTest {

    @Test
    void usesTheConnectionAddressByDefaultAndIgnoresForwardedFor() {
        ClientAddressResolver r = new ClientAddressResolver("");
        assertThat(r.resolve("203.0.113.9", "1.2.3.4")).isEqualTo("203.0.113.9");
        assertThat(r.resolve("203.0.113.9", null)).isEqualTo("203.0.113.9");
    }

    @Test
    void ignoresForwardedForFromAnUntrustedPeer() {
        ClientAddressResolver r = new ClientAddressResolver("10.0.0.0/8");
        // a client talking to us directly cannot choose its own rate-limit identity
        assertThat(r.resolve("203.0.113.9", "1.2.3.4")).isEqualTo("203.0.113.9");
    }

    @Test
    void honorsForwardedForFromATrustedProxyUsingTheRightmostUntrustedEntry() {
        ClientAddressResolver r = new ClientAddressResolver("10.0.0.0/8, 192.168.1.5");
        assertThat(r.resolve("10.1.2.3", "198.51.100.7")).isEqualTo("198.51.100.7");
        // a spoofed leftmost value is skipped: the right-most non-proxy address wins
        assertThat(r.resolve("10.1.2.3", "6.6.6.6, 198.51.100.7, 10.9.9.9")).isEqualTo("198.51.100.7");
        assertThat(r.resolve("192.168.1.5", "198.51.100.7")).isEqualTo("198.51.100.7");
    }

    @Test
    void fallsBackToTheConnectionAddressForMalformedOrAllTrustedChains() {
        ClientAddressResolver r = new ClientAddressResolver("10.0.0.0/8");
        assertThat(r.resolve("10.1.2.3", "not-an-ip")).isEqualTo("10.1.2.3");
        assertThat(r.resolve("10.1.2.3", "evil.example.com")).isEqualTo("10.1.2.3"); // never resolved via DNS
        assertThat(r.resolve("10.1.2.3", "10.5.5.5, 10.6.6.6")).isEqualTo("10.1.2.3");
        assertThat(r.resolve("10.1.2.3", " ")).isEqualTo("10.1.2.3");
    }

    @Test
    void supportsIpv6AndRejectsBadConfiguration() {
        ClientAddressResolver r = new ClientAddressResolver("fd00::/8");
        assertThat(r.resolve("fd00::1", "2001:db8::7")).isEqualTo("2001:db8::7");
        assertThat(r.resolve("2001:db8::99", "1.2.3.4")).isEqualTo("2001:db8::99");
        assertThatThrownBy(() -> new ClientAddressResolver("proxy.example.com")).isInstanceOf(IllegalArgumentException.class);
        assertThatThrownBy(() -> new ClientAddressResolver("10.0.0.0/33")).isInstanceOf(IllegalArgumentException.class);
    }
}
