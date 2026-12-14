package com.tep.server.dashboard;

import java.math.BigDecimal;
import java.math.RoundingMode;
import java.time.LocalDate;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Locale;
import java.util.Map;

import com.tep.server.reporting.Reports.Dashboard;
import com.tep.server.reporting.Reports.DayRow;
import com.tep.server.reporting.Reports.GroupRow;
import com.tep.server.reporting.Reports.Quality;
import com.tep.server.reporting.Reports.SizeRow;
import com.tep.server.reporting.Reports.Summary;

/** Pre-formatted values for the template (all rendered with th:text, so everything is HTML-escaped). */
public final class DashboardView {

    public record Bar(int x, int y, int w, int h, String label) {
    }

    public record Row(String key, boolean other, String events, String spend, String tokens, String output, String cacheHit, int bar,
                      boolean lowerBound) {
    }

    public record Large(String model, String source, String requests, String avgSent, String maxSent, String avgOutput) {
    }

    public record Flag(String label, String count, String note) {
    }

    public static final int CHART_W = 900, CHART_H = 160;

    public String from, to, events, spend, dollarsSaved, tokensSaved, savingsEvents, tokensSent, tokensOutput, cacheHit;
    public boolean savingsNegative, lowerBound;
    public String lowerBoundSpend, lowerBoundEvents;
    public List<String> caveats = new ArrayList<>();
    public List<Flag> flags = new ArrayList<>();
    public List<Bar> bars = new ArrayList<>();
    public String chartMax, chartFirst, chartLast;
    public List<Row> byModel, byUser, bySource;
    public List<Large> largest = new ArrayList<>();

    public static String money(BigDecimal v) {
        BigDecimal r = v.setScale(4, RoundingMode.HALF_UP);
        return (r.signum() < 0 ? "-$" : "$") + r.abs().toPlainString();
    }

    public static String num(long v) {
        return String.format(Locale.ROOT, "%,d", v);
    }

    static String pct(BigDecimal ratio) {
        return ratio == null ? "n/a" : ratio.multiply(BigDecimal.valueOf(100)).setScale(1, RoundingMode.HALF_UP).toPlainString() + "%";
    }

    public static DashboardView of(Dashboard d) {
        Summary s = d.summary();
        DashboardView v = new DashboardView();
        v.from = s.from().toString();
        v.to = s.to().toString();
        v.events = num(s.events());
        v.spend = money(s.spend());
        v.lowerBound = s.lowerBound();
        v.lowerBoundSpend = money(s.lowerBoundSpend());
        v.lowerBoundEvents = num(s.lowerBoundEvents());
        v.dollarsSaved = money(s.dollarsSaved());
        v.savingsNegative = s.dollarsSaved().signum() < 0;
        v.tokensSaved = num(s.tokensSaved());
        v.savingsEvents = num(s.savingsEvents());
        v.tokensSent = num(s.tokensSent());
        v.tokensOutput = num(s.tokensOutput());
        v.cacheHit = pct(s.cacheHitRate());
        Quality q = s.quality();
        v.flags.add(new Flag("Unpriced", num(q.unpriced()), "No price for the model at event time. Excluded from dollar totals."));
        v.flags.add(new Flag("Usage unavailable", num(q.usageUnavailable()), "Stream completed but the provider sent no usage. Counts and cost are empty; excluded from totals and savings."));
        v.flags.add(new Flag("Stream interrupted", num(q.streamInterrupted()), "Connection broke before final usage. Only observed counts recorded; cost is a lower bound; excluded from savings."));
        v.flags.add(new Flag("Approximate cost", num(q.approximateCost()), "Cost priced approximately (cache writes at the input rate, or an interrupted stream). Included in dollar totals."));
        v.flags.add(new Flag("Sent exceeds original", num(q.sentExceedsOriginal()), "A technique expanded content or an estimate was off. Included, so savings can be negative."));
        v.flags.add(new Flag("Pricing tier unmodeled", num(q.pricingTierUnmodeled()), "Prompt above the model's standard size threshold or a non-standard service tier. The price tier is not modeled, so cost is approximate (also counted under Approximate cost)."));
        v.flags.add(new Flag("Timestamp out of range", num(q.timestampOutOfRange()), "Client timestamp was not sane; server time used."));
        if (s.lowerBound()) {
            v.caveats.add("LOWER BOUND: " + num(s.lowerBoundEvents()) + " interrupted stream(s) contribute " + money(s.lowerBoundSpend())
                    + " to spend and partial token counts. Spend and token totals are lower bounds (only observed counts, never estimated).");
        }
        if (q.approximateCost() > 0) v.caveats.add("Dollar totals include " + num(q.approximateCost()) + " event(s) with approximate cost.");
        if (q.unpriced() > 0) v.caveats.add(num(q.unpriced()) + " unpriced event(s) are not in dollar totals; load prices to include them.");
        if (q.usageUnavailable() + q.streamInterrupted() > 0) {
            v.caveats.add(num(q.usageUnavailable() + q.streamInterrupted()) + " event(s) have missing or partial usage, so token and dollar totals may be understated.");
        }
        if (q.sentExceedsOriginal() > 0) v.caveats.add(num(q.sentExceedsOriginal()) + " event(s) sent more than the original (negative savings are included).");

        chart(v, d.byDay(), s.from(), s.to());
        v.byModel = rows(d.byModel());
        v.byUser = rows(d.byUser());
        v.bySource = rows(d.bySource());
        for (SizeRow r : d.largestRequests()) {
            v.largest.add(new Large(r.provider() + "/" + r.model(), r.source(), num(r.requests()), num(r.avgTokensSent()),
                    num(r.maxTokensSent()), num(r.avgOutputTokens())));
        }
        return v;
    }

    private static void chart(DashboardView v, List<DayRow> days, LocalDate from, LocalDate to) {
        Map<LocalDate, DayRow> byDay = new HashMap<>();
        days.forEach(r -> byDay.put(r.day(), r));
        List<LocalDate> axis = new ArrayList<>();
        for (LocalDate d = from; !d.isAfter(to); d = d.plusDays(1)) axis.add(d);
        BigDecimal max = days.stream().map(DayRow::spend).max(BigDecimal::compareTo).orElse(BigDecimal.ZERO);
        v.chartMax = money(max);
        v.chartFirst = from + " (UTC)";
        v.chartLast = to + " (UTC)";
        int n = axis.size();
        double slot = (double) CHART_W / n;
        int w = Math.max(1, (int) Math.floor(slot) - (slot >= 4 ? 1 : 0));
        for (int i = 0; i < n; i++) {
            DayRow r = byDay.get(axis.get(i));
            BigDecimal spend = r == null ? BigDecimal.ZERO : r.spend();
            int h = max.signum() == 0 ? 0 : spend.multiply(BigDecimal.valueOf(CHART_H)).divide(max, 0, RoundingMode.HALF_UP).intValue();
            v.bars.add(new Bar((int) Math.floor(i * slot), CHART_H - h, w, h,
                    axis.get(i) + " UTC: " + money(spend) + (r != null && r.lowerBoundEvents() > 0 ? " (lower bound)" : "")));
        }
    }

    private static List<Row> rows(List<GroupRow> groups) {
        BigDecimal max = groups.stream().map(GroupRow::spend).max(BigDecimal::compareTo).orElse(BigDecimal.ZERO);
        List<Row> out = new ArrayList<>();
        for (GroupRow g : groups) {
            int bar = max.signum() == 0 ? 0 : g.spend().multiply(BigDecimal.valueOf(100)).divide(max, 0, RoundingMode.HALF_UP).intValue();
            out.add(new Row(g.key(), g.other(), num(g.events()), money(g.spend()), num(g.tokensSent()), num(g.tokensOutput()),
                    pct(g.cacheHitRate()), bar, g.lowerBoundEvents() > 0));
        }
        return out;
    }
}
