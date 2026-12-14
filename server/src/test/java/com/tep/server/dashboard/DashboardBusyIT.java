package com.tep.server.dashboard;

import static org.assertj.core.api.Assertions.assertThat;
import static org.mockito.ArgumentMatchers.any;
import static org.mockito.ArgumentMatchers.anyLong;
import static org.mockito.Mockito.when;

import java.util.Map;
import java.util.regex.Matcher;
import java.util.regex.Pattern;

import org.junit.jupiter.api.Test;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.test.mock.mockito.MockBean;
import org.springframework.boot.test.web.server.LocalServerPort;

import com.tep.server.IntegrationTestBase;
import com.tep.server.TestData;
import com.tep.server.TestHttp;
import com.tep.server.TestHttp.Resp;
import com.tep.server.auth.ApiKeyRepository;
import com.tep.server.auth.ApiKeys;
import com.tep.server.auth.ProjectRepository;
import com.tep.server.reporting.ReportingService;
import com.tep.server.reporting.ReportingService.BusyException;

/** When the dashboard cannot get a computation slot in time, the browser gets a 503 "busy, retry" page. */
class DashboardBusyIT extends IntegrationTestBase {

    @MockBean ReportingService mocked;
    @LocalServerPort int port;
    @Autowired ProjectRepository projects;
    @Autowired ApiKeyRepository apiKeys;

    @Test
    void busyDashboardReturns503WithRetryAfterAndAClearMessage() {
        TestData data = new TestData(jdbc, projects, apiKeys);
        String readKey = data.key(data.project("busy"), ApiKeys.READ);
        when(mocked.range(any(), any())).thenReturn(new ReportingService.Range(java.time.LocalDate.now(), java.time.LocalDate.now()));
        when(mocked.dashboard(anyLong(), any())).thenThrow(new BusyException());

        TestHttp http = new TestHttp(port, true);
        Matcher m = Pattern.compile("name=\"_csrf\" value=\"([^\"]+)\"").matcher(http.get("/dashboard/login", null).body());
        assertThat(m.find()).isTrue();
        assertThat(http.postForm("/dashboard/login", Map.of("key", readKey, "_csrf", m.group(1)), Map.of()).status()).isEqualTo(303);

        Resp r = http.get("/dashboard", null);
        assertThat(r.status()).isEqualTo(503);
        assertThat(r.header("retry-after")).isEqualTo("10");
        assertThat(r.body()).contains("busy").contains("retry");
    }
}
