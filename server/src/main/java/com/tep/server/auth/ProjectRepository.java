package com.tep.server.auth;

import java.util.Optional;

import org.springframework.jdbc.core.simple.JdbcClient;
import org.springframework.stereotype.Repository;

@Repository
public class ProjectRepository {

    private final JdbcClient jdbc;

    public ProjectRepository(JdbcClient jdbc) {
        this.jdbc = jdbc;
    }

    public long insert(String name) {
        return jdbc.sql("INSERT INTO projects (name) VALUES (:n) RETURNING id")
                .param("n", name)
                .query(Long.class)
                .single();
    }

    /** Looks a project up by numeric id or by name. */
    public Optional<Long> findId(String idOrName) {
        return jdbc.sql("SELECT id FROM projects WHERE name = :n OR id::text = :n LIMIT 1")
                .param("n", idOrName)
                .query(Long.class)
                .optional();
    }
}
