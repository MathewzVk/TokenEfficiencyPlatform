package com.tep.server.events;

import java.util.List;

import com.fasterxml.jackson.annotation.JsonInclude;

/** ignoredUnknownFields counts unknown (non-cost) fields that were ignored across the whole batch. */
public record IngestResponse(int accepted, int duplicates, int failed, int ignoredUnknownFields,
                             List<EventResult> results) {

    @JsonInclude(JsonInclude.Include.NON_EMPTY)
    public record EventResult(int index, String status, Boolean unpriced, List<String> dataQuality, String error) {
        static EventResult accepted(int i, boolean unpriced, List<String> dataQuality) {
            return new EventResult(i, "accepted", unpriced, dataQuality, null);
        }

        static EventResult duplicate(int i) {
            return new EventResult(i, "accepted (duplicate)", null, null, null);
        }

        static EventResult error(int i, String reason) {
            return new EventResult(i, "error", null, null, reason);
        }
    }
}
