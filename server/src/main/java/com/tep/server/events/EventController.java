package com.tep.server.events;

import java.util.ArrayList;
import java.util.List;
import java.util.Map;

import com.fasterxml.jackson.databind.JsonNode;
import com.tep.server.auth.ApiKeyFilter;

import org.springframework.http.HttpStatus;
import org.springframework.http.ResponseEntity;
import org.springframework.http.converter.HttpMessageNotReadableException;
import org.springframework.web.bind.annotation.ExceptionHandler;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestAttribute;
import org.springframework.web.bind.annotation.RequestBody;
import org.springframework.web.bind.annotation.RestController;

@RestController
public class EventController {

    private final EventService service;

    public EventController(EventService service) {
        this.service = service;
    }

    /** 200 if every event was accepted (or a duplicate), 207 if any event failed. */
    @PostMapping("/v1/events")
    public ResponseEntity<?> ingest(@RequestAttribute(ApiKeyFilter.PROJECT_ID_ATTR) long projectId,
                                    @RequestBody JsonNode body) {
        JsonNode arr = body.get("events");
        if (arr == null || !arr.isArray()) {
            return bad("body must be an object with an \"events\" array");
        }
        if (arr.isEmpty() || arr.size() > service.maxBatch()) {
            return bad("events must contain 1.." + service.maxBatch() + " items");
        }
        List<JsonNode> raw = new ArrayList<>(arr.size());
        arr.forEach(raw::add);
        IngestResponse res = service.ingest(projectId, raw);
        return ResponseEntity.status(res.failed() > 0 ? HttpStatus.MULTI_STATUS : HttpStatus.OK).body(res);
    }

    @ExceptionHandler(HttpMessageNotReadableException.class)
    public ResponseEntity<?> malformed() {
        return bad("malformed JSON");
    }

    private static ResponseEntity<?> bad(String msg) {
        return ResponseEntity.badRequest().body(Map.of("error", msg));
    }
}
