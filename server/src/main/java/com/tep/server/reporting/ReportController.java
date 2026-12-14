package com.tep.server.reporting;

import java.time.LocalDate;
import java.util.List;
import java.util.Map;

import com.tep.server.auth.ApiKeyFilter;
import com.tep.server.reporting.ReportingService.InvalidRangeException;
import com.tep.server.reporting.Reports.DayRow;
import com.tep.server.reporting.Reports.GroupRow;
import com.tep.server.reporting.Reports.SizeRow;
import com.tep.server.reporting.Reports.Summary;

import org.springframework.format.annotation.DateTimeFormat;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.ExceptionHandler;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.RequestAttribute;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RequestParam;
import org.springframework.web.bind.annotation.RestController;

/**
 * JSON reports for read keys. The project always comes from the authenticated key; any project parameter is ignored.
 * from/to are inclusive UTC dates (YYYY-MM-DD), default last 30 days, max 366 days.
 */
@RestController
@RequestMapping("/v1/reports")
public class ReportController {

    private final ReportingService service;

    public ReportController(ReportingService service) {
        this.service = service;
    }

    @GetMapping("/summary")
    public Summary summary(@RequestAttribute(ApiKeyFilter.PROJECT_ID_ATTR) long project, @RequestParam(required = false) @DateTimeFormat(iso = DateTimeFormat.ISO.DATE) LocalDate from,
                           @RequestParam(required = false) @DateTimeFormat(iso = DateTimeFormat.ISO.DATE) LocalDate to) {
        return service.summary(project, service.range(from, to));
    }

    @GetMapping("/by-day")
    public List<DayRow> byDay(@RequestAttribute(ApiKeyFilter.PROJECT_ID_ATTR) long project, @RequestParam(required = false) @DateTimeFormat(iso = DateTimeFormat.ISO.DATE) LocalDate from,
                              @RequestParam(required = false) @DateTimeFormat(iso = DateTimeFormat.ISO.DATE) LocalDate to) {
        return service.byDay(project, service.range(from, to));
    }

    @GetMapping("/by-model")
    public List<GroupRow> byModel(@RequestAttribute(ApiKeyFilter.PROJECT_ID_ATTR) long project, @RequestParam(required = false) @DateTimeFormat(iso = DateTimeFormat.ISO.DATE) LocalDate from,
                                  @RequestParam(required = false) @DateTimeFormat(iso = DateTimeFormat.ISO.DATE) LocalDate to) {
        return service.byModel(project, service.range(from, to));
    }

    @GetMapping("/by-user")
    public List<GroupRow> byUser(@RequestAttribute(ApiKeyFilter.PROJECT_ID_ATTR) long project, @RequestParam(required = false) @DateTimeFormat(iso = DateTimeFormat.ISO.DATE) LocalDate from,
                                 @RequestParam(required = false) @DateTimeFormat(iso = DateTimeFormat.ISO.DATE) LocalDate to) {
        return service.byUser(project, service.range(from, to));
    }

    @GetMapping("/by-source")
    public List<GroupRow> bySource(@RequestAttribute(ApiKeyFilter.PROJECT_ID_ATTR) long project, @RequestParam(required = false) @DateTimeFormat(iso = DateTimeFormat.ISO.DATE) LocalDate from,
                                   @RequestParam(required = false) @DateTimeFormat(iso = DateTimeFormat.ISO.DATE) LocalDate to) {
        return service.bySource(project, service.range(from, to));
    }

    @GetMapping("/largest-requests")
    public List<SizeRow> largest(@RequestAttribute(ApiKeyFilter.PROJECT_ID_ATTR) long project, @RequestParam(required = false) @DateTimeFormat(iso = DateTimeFormat.ISO.DATE) LocalDate from,
                                 @RequestParam(required = false) @DateTimeFormat(iso = DateTimeFormat.ISO.DATE) LocalDate to) {
        return service.largestRequests(project, service.range(from, to));
    }

    @ExceptionHandler(InvalidRangeException.class)
    public ResponseEntity<?> badRange(InvalidRangeException e) {
        return ResponseEntity.badRequest().body(Map.of("error", e.getMessage()));
    }

    @ExceptionHandler(org.springframework.web.method.annotation.MethodArgumentTypeMismatchException.class)
    public ResponseEntity<?> badParam() {
        return ResponseEntity.badRequest().body(Map.of("error", "from/to must be dates in YYYY-MM-DD format"));
    }
}
