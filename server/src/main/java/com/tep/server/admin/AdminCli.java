package com.tep.server.admin;

import java.nio.file.Path;

import com.tep.server.auth.ApiKeyRepository;
import com.tep.server.auth.ApiKeys;
import com.tep.server.auth.ProjectRepository;
import com.tep.server.pricing.PriceCsvImporter;

import org.springframework.boot.ApplicationArguments;
import org.springframework.boot.ApplicationRunner;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.stereotype.Component;

/**
 * Admin commands, run as e.g.
 * <pre>
 * java -jar tep-server.jar --tep.cli=create-project --name=demo          (creates an ingest key)
 * java -jar tep-server.jar --tep.cli=create-key --project=demo --scope=read
 * java -jar tep-server.jar --tep.cli=import-prices --file=prices.csv
 * </pre>
 * A generated API key is printed once to stdout; only its SHA-256 hash and a short prefix are stored. It is never logged.
 */
@Component
@ConditionalOnProperty("tep.cli")
public class AdminCli implements ApplicationRunner {

    private final ProjectRepository projects;
    private final ApiKeyRepository keys;
    private final PriceCsvImporter importer;

    public AdminCli(ProjectRepository projects, ApiKeyRepository keys, PriceCsvImporter importer) {
        this.projects = projects;
        this.keys = keys;
        this.importer = importer;
    }

    @Override
    public void run(ApplicationArguments args) throws Exception {
        String cmd = args.getOptionValues("tep.cli").get(0);
        switch (cmd) {
            case "create-project" -> {
                String name = require(args, "name");
                long id = projects.insert(name);
                System.out.println("Project '" + name + "' created (id=" + id + ").");
                issueKey(id, ApiKeys.INGEST);
            }
            case "create-key" -> {
                String project = require(args, "project");
                long id = projects.findId(project).orElseThrow(() -> new IllegalArgumentException("no such project: " + project));
                String scope = require(args, "scope");
                if (!scope.equals(ApiKeys.INGEST) && !scope.equals(ApiKeys.READ)) {
                    throw new IllegalArgumentException("--scope must be ingest or read");
                }
                issueKey(id, scope);
            }
            case "import-prices" -> System.out.println("Imported " + importer.importFile(Path.of(require(args, "file"))) + " price rows.");
            default -> throw new IllegalArgumentException("unknown command: " + cmd + " (create-project | create-key | import-prices)");
        }
    }

    private void issueKey(long projectId, String scope) {
        String key = ApiKeys.generate(scope);
        keys.insert(projectId, ApiKeys.hash(key), ApiKeys.displayPrefix(key), scope);
        System.out.println(scope + " API key for project " + projectId + " (shown once, store it now): " + key);
    }

    private static String require(ApplicationArguments args, String opt) {
        var v = args.getOptionValues(opt);
        if (v == null || v.isEmpty() || v.get(0).isBlank()) {
            throw new IllegalArgumentException("missing --" + opt + "=...");
        }
        return v.get(0);
    }
}
