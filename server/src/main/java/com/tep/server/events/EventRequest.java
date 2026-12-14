package com.tep.server.events;

import java.time.Instant;
import java.util.UUID;

import com.fasterxml.jackson.databind.JsonNode;

import jakarta.validation.constraints.NotBlank;
import jakarta.validation.constraints.NotNull;
import jakarta.validation.constraints.PositiveOrZero;
import jakarta.validation.constraints.Size;

/**
 * One usage event as sent by a client (snake_case JSON). Costs are computed server-side; sending cost_actual or
 * cost_without_savings is rejected. Other unknown fields are ignored and counted in the response.
 * <p>
 * Token semantics: tokens_sent is the provider-reported total input tokens (cached and cache-creation tokens
 * included); tokens_original = tokens_sent + estimated tokens removed by the saver. cached_tokens and
 * cache_creation_tokens are disjoint subsets of tokens_sent; reasoning_tokens is a subset of output_tokens.
 * If usage_unavailable is true (response completed, no usage reported) all token counts must be absent and are stored
 * as NULL. If stream_interrupted is true (connection broke before the final usage) only observed counts are present.
 * See docs/event-schema.md.
 */
public record EventRequest(
        @NotNull UUID eventId,
        @NotBlank @Size(max = 200) String model,
        @NotBlank @Size(max = 100) String provider,
        @PositiveOrZero Long tokensOriginal,
        @PositiveOrZero Long tokensSent,
        @PositiveOrZero Long cachedTokens,
        @PositiveOrZero Long cacheCreationTokens,
        @PositiveOrZero Long outputTokens,
        @PositiveOrZero Long reasoningTokens,
        Boolean usageUnavailable,
        Boolean streamInterrupted,
        @NotNull @PositiveOrZero Long latencyMs,
        @NotBlank @Size(max = 100) String source,
        @NotBlank @Size(max = 200) String userId,
        Long projectId,
        JsonNode tags,
        @Size(max = 100) String techniqueApplied,
        Instant createdAt) {
}
