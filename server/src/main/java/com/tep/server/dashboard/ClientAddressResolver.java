package com.tep.server.dashboard;

import java.net.InetAddress;
import java.util.ArrayList;
import java.util.List;
import java.util.regex.Pattern;

import org.springframework.beans.factory.annotation.Value;
import org.springframework.stereotype.Component;

/**
 * Identifies the client for the sign-in rate limit. By default this is the connection's remote address. X-Forwarded-For
 * is honored only when the connection comes from an explicitly configured trusted proxy (tep.dashboard.trusted-proxies,
 * comma-separated IPs or CIDRs); then the right-most entry that is not itself a trusted proxy is used. Anything else
 * (no trusted proxies configured, untrusted peer, malformed header) falls back to the remote address, so a client can
 * never choose its own rate-limit identity.
 */
@Component
public class ClientAddressResolver {

    private static final Pattern IPV4 = Pattern.compile("^(\\d{1,3})(\\.\\d{1,3}){3}$");
    private static final Pattern IPV6 = Pattern.compile("^[0-9a-fA-F:.]+$");

    private record Cidr(byte[] network, int prefix) {
        boolean contains(byte[] addr) {
            if (addr.length != network.length) return false;
            int full = prefix / 8, rem = prefix % 8;
            for (int i = 0; i < full; i++) if (addr[i] != network[i]) return false;
            if (rem == 0) return true;
            int mask = 0xFF << (8 - rem);
            return (addr[full] & mask) == (network[full] & mask);
        }
    }

    private final List<Cidr> trusted = new ArrayList<>();

    public ClientAddressResolver(@Value("${tep.dashboard.trusted-proxies:}") String csv) {
        for (String raw : csv.split(",")) {
            String s = raw.trim();
            if (s.isEmpty()) continue;
            String[] parts = s.split("/", 2);
            byte[] ip = literal(parts[0]);
            if (ip == null) throw new IllegalArgumentException("tep.dashboard.trusted-proxies: not an IP address or CIDR: " + s);
            int prefix = parts.length == 2 ? Integer.parseInt(parts[1].trim()) : ip.length * 8;
            if (prefix < 0 || prefix > ip.length * 8) throw new IllegalArgumentException("invalid CIDR prefix in trusted-proxies: " + s);
            trusted.add(new Cidr(ip, prefix));
        }
    }

    /** Parses an IP literal without ever doing a DNS lookup; null if it is not a literal. */
    private static byte[] literal(String s) {
        try {
            boolean v4 = IPV4.matcher(s).matches();
            if (!v4 && !(s.contains(":") && IPV6.matcher(s).matches())) return null;
            return InetAddress.getByName(s).getAddress();
        } catch (Exception e) {
            return null;
        }
    }

    private boolean isTrusted(byte[] ip) {
        for (Cidr c : trusted) if (c.contains(ip)) return true;
        return false;
    }

    public String resolve(String remoteAddr, String forwardedFor) {
        if (trusted.isEmpty() || forwardedFor == null || forwardedFor.isBlank()) return remoteAddr;
        byte[] peer = literal(remoteAddr);
        if (peer == null || !isTrusted(peer)) return remoteAddr;
        String[] chain = forwardedFor.split(",");
        for (int i = chain.length - 1; i >= 0; i--) {
            String candidate = chain[i].trim();
            byte[] ip = literal(candidate);
            if (ip == null) return remoteAddr;           // malformed: do not trust anything in this header
            if (!isTrusted(ip)) return candidate;        // right-most address that is not one of our proxies
        }
        return remoteAddr;
    }
}
