package com.frostloom.market.trade;

import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.List;

/** Reads a migration and splits it into statements, the way Flyway does. */
public final class MigrationSql {

    private MigrationSql() {
    }

    public static List<String> statements(String resource) throws IOException {
        String sql;
        try (InputStream in = MigrationSql.class.getClassLoader().getResourceAsStream(resource)) {
            if (in == null) {
                throw new IllegalStateException(resource + " must be on the test classpath");
            }
            sql = new String(in.readAllBytes(), StandardCharsets.UTF_8);
        }
        return split(sql);
    }

    /**
     * Splits on {@code ;} without breaking on one inside a string literal or a
     * line comment.
     *
     * <p>A naive split cut {@code COMMENT 'the current lease; only it may act'}
     * in half and reported a syntax error the migration did not have.
     */
    public static List<String> split(String sql) {
        List<String> statements = new ArrayList<>();
        StringBuilder current = new StringBuilder();
        boolean inString = false;
        boolean inLineComment = false;
        for (int i = 0; i < sql.length(); i++) {
            char c = sql.charAt(i);
            if (inLineComment) {
                if (c == '\n') {
                    inLineComment = false;
                    current.append(c);
                }
                continue;
            }
            if (!inString && c == '-' && i + 1 < sql.length() && sql.charAt(i + 1) == '-') {
                inLineComment = true;
                i++;
                continue;
            }
            if (c == '\'') {
                if (inString && i + 1 < sql.length() && sql.charAt(i + 1) == '\'') {
                    current.append("''");
                    i++;
                    continue;
                }
                inString = !inString;
            }
            if (c == ';' && !inString) {
                if (!current.toString().isBlank()) {
                    statements.add(current.toString());
                }
                current.setLength(0);
                continue;
            }
            current.append(c);
        }
        if (!current.toString().isBlank()) {
            statements.add(current.toString());
        }
        return statements;
    }
}
