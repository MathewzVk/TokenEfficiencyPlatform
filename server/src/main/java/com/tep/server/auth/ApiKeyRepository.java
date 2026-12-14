package com.tep.server.auth;

import java.util.Optional;

import org.springframework.jdbc.core.simple.JdbcClient;
import org.springframework.stereotype.Repository;

@Repository
public class ApiKeyRepository {

    public record KeyInfo(long projectId, String scope) {
    }

    private final JdbcClient jdbc;

    public ApiKeyRepository(JdbcClient jdbc) {
        this.jdbc = jdbc;
    }

    public Optional<KeyInfo> findActive(String keyHash) {
        return jdbc.sql("SELECT project_id, scope FROM api_keys WHERE key_hash = :h AND revoked_at IS NULL")
                .param("h", keyHash)
                .query((rs, n) -> new KeyInfo(rs.getLong("project_id"), rs.getString("scope")))
                .optional();
    }

    public void insert(long projectId, String keyHash, String keyPrefix, String scope) {
        jdbc.sql("INSERT INTO api_keys (project_id, key_hash, key_prefix, scope) VALUES (:p, :h, :x, :s)")
                .param("p", projectId)
                .param("h", keyHash)
                .param("x", keyPrefix)
                .param("s", scope)
                .update();
    }

    public void insert(long projectId, String keyHash, String keyPrefix) {
        insert(projectId, keyHash, keyPrefix, ApiKeys.INGEST);
    }
}
