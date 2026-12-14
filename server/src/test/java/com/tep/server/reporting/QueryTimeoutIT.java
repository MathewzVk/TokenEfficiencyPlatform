package com.tep.server.reporting;

import static org.assertj.core.api.Assertions.assertThat;
import static org.assertj.core.api.Assertions.assertThatThrownBy;

import org.junit.jupiter.api.Test;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.dao.QueryTimeoutException;
import org.springframework.test.context.TestPropertySource;

import com.tep.server.IntegrationTestBase;

/** Dashboard queries are cancelled after tep.dashboard.query-timeout (set to 1s here; the default is 15s). */
@TestPropertySource(properties = "tep.dashboard.query-timeout=1s")
class QueryTimeoutIT extends IntegrationTestBase {

    @Autowired ReportingRepository repo;

    @Test
    void aSlowDashboardQueryIsCancelledAfterTheTimeout() {
        long t = System.nanoTime();
        assertThatThrownBy(() -> repo.client().sql("SELECT pg_sleep(5)").query().singleRow())
                .isInstanceOf(QueryTimeoutException.class);
        assertThat((System.nanoTime() - t) / 1_000_000).as("cancelled near 1s, not after the 5s sleep").isLessThan(3_000);
    }

    @Test
    void ingestionQueriesAreNotSubjectToTheDashboardTimeout() {
        // the shared JdbcTemplate has no timeout: a 2s query succeeds
        assertThat(jdbc.queryForObject("SELECT 1 FROM (SELECT pg_sleep(2)) s", Integer.class)).isEqualTo(1);
    }
}
