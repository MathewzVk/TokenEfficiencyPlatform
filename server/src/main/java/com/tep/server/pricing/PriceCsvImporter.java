package com.tep.server.pricing;

import java.io.IOException;
import java.math.BigDecimal;
import java.nio.file.Files;
import java.nio.file.Path;
import java.time.Instant;
import java.time.LocalDate;
import java.time.ZoneOffset;
import java.util.ArrayList;
import java.util.List;

import org.springframework.stereotype.Component;
import org.springframework.transaction.annotation.Transactional;

/**
 * Loads prices from a simple CSV (no quoting). Header must be exactly
 * provider,model,input_per_mtok,cached_input_per_mtok,output_per_mtok,effective_from,cache_write_per_mtok.
 * cached_input_per_mtok and cache_write_per_mtok may be empty.
 * Lines starting with '#' are ignored. Rows whose model starts with REPLACE_ME are rejected.
 * All-or-nothing: if any row is invalid nothing is imported.
 */
@Component
public class PriceCsvImporter {

    static final String HEADER_BASE = "provider,model,input_per_mtok,cached_input_per_mtok,output_per_mtok,effective_from,cache_write_per_mtok";
    static final String HEADER = HEADER_BASE + ",standard_max_input_tokens";
    static final String PLACEHOLDER_PREFIX = "REPLACE_ME";

    private final PriceRepository prices;

    public PriceCsvImporter(PriceRepository prices) {
        this.prices = prices;
    }

    @Transactional
    public int importFile(Path file) throws IOException {
        List<ModelPrice> parsed = parse(Files.readAllLines(file));
        parsed.forEach(prices::upsert);
        return parsed.size();
    }

    static List<ModelPrice> parse(List<String> lines) {
        List<String> errors = new ArrayList<>();
        List<ModelPrice> out = new ArrayList<>();
        boolean headerSeen = false;
        for (int i = 0; i < lines.size(); i++) {
            String line = lines.get(i).trim();
            if (line.isEmpty() || line.startsWith("#")) {
                continue;
            }
            int lineNo = i + 1;
            if (!headerSeen) {
                if (!line.equals(HEADER) && !line.equals(HEADER_BASE)) {
                    throw new IllegalArgumentException("line " + lineNo + ": expected header " + HEADER + " (the last column is optional)");
                }
                headerSeen = true;
                continue;
            }
            try {
                out.add(parseRow(line));
            } catch (RuntimeException e) {
                errors.add("line " + lineNo + ": " + e.getMessage());
            }
        }
        if (!headerSeen) {
            throw new IllegalArgumentException("missing header " + HEADER);
        }
        if (!errors.isEmpty()) {
            throw new IllegalArgumentException("import aborted, nothing written:\n" + String.join("\n", errors));
        }
        return out;
    }

    private static ModelPrice parseRow(String line) {
        String[] c = line.split(",", -1);
        if (c.length != 7 && c.length != 8) {
            throw new IllegalArgumentException("expected 7 or 8 columns, got " + c.length);
        }
        String provider = c[0].trim();
        String model = c[1].trim();
        if (provider.isEmpty() || model.isEmpty()) {
            throw new IllegalArgumentException("provider and model are required");
        }
        if (model.startsWith(PLACEHOLDER_PREFIX) || provider.startsWith(PLACEHOLDER_PREFIX)) {
            throw new IllegalArgumentException("placeholder row, replace with real values or delete it");
        }
        BigDecimal input = nonNegative(c[2], "input_per_mtok");
        BigDecimal cached = c[3].isBlank() ? null : nonNegative(c[3], "cached_input_per_mtok");
        BigDecimal output = nonNegative(c[4], "output_per_mtok");
        BigDecimal write = c[6].isBlank() ? null : nonNegative(c[6], "cache_write_per_mtok");
        Long maxIn = null;
        if (c.length == 8 && !c[7].isBlank()) {
            try {
                maxIn = Long.parseLong(c[7].trim());
            } catch (NumberFormatException e) {
                throw new IllegalArgumentException("standard_max_input_tokens is not an integer");
            }
            if (maxIn <= 0) {
                throw new IllegalArgumentException("standard_max_input_tokens must be > 0");
            }
        }
        return new ModelPrice(provider, model, input, cached, output, write, parseDate(c[5].trim()), maxIn);
    }

    private static BigDecimal nonNegative(String s, String name) {
        BigDecimal v;
        try {
            v = new BigDecimal(s.trim());
        } catch (NumberFormatException e) {
            throw new IllegalArgumentException(name + " is not a number");
        }
        if (v.signum() < 0) {
            throw new IllegalArgumentException(name + " must be >= 0");
        }
        return v;
    }

    private static Instant parseDate(String s) {
        try {
            return s.length() == 10 ? LocalDate.parse(s).atStartOfDay().toInstant(ZoneOffset.UTC) : Instant.parse(s);
        } catch (RuntimeException e) {
            throw new IllegalArgumentException("effective_from must be YYYY-MM-DD or ISO-8601 instant (UTC)");
        }
    }
}
