package com.frostloom.market.account;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import java.io.IOException;
import java.net.URI;
import java.net.http.HttpClient;
import java.net.http.HttpRequest;
import java.net.http.HttpResponse;
import java.time.Duration;
import java.util.Optional;

/**
 * Billing's workspace access check, as Edge and Trade consume it.
 *
 * <p>Billing owns workspace membership and roles. This client only asks it,
 * for one verified subject and one workspace id, whether that subject is an
 * active member and what the membership permits. A 403 or 404 from Billing is a
 * real refusal (empty); a missing configuration, network failure, 401, 5xx or
 * malformed answer raises {@link WorkspaceAuthorityUnavailableException} so
 * callers fail closed instead of guessing.
 */
public final class BillingWorkspaceClient {

    /** The access Billing grants an active member of one workspace. */
    public record WorkspaceGrant(long workspaceId, String role, String kind) {

        public boolean isOwner() {
            return "OWNER".equals(role);
        }
    }

    private static final ObjectMapper JSON = new ObjectMapper();
    private static final Duration DEFAULT_TIMEOUT = Duration.ofSeconds(3);

    private final URI baseUri;
    private final String controlToken;
    private final HttpClient http;
    private final Duration timeout;

    public BillingWorkspaceClient(String adminUrl, String controlToken) {
        this(adminUrl, controlToken,
                HttpClient.newBuilder()
                        .connectTimeout(Duration.ofSeconds(2))
                        .followRedirects(HttpClient.Redirect.NEVER)
                        .build(),
                DEFAULT_TIMEOUT);
    }

    BillingWorkspaceClient(String adminUrl, String controlToken, HttpClient http,
            Duration timeout) {
        String trimmed = adminUrl == null ? "" : adminUrl.trim();
        if (trimmed.isEmpty()) {
            this.baseUri = null;
        } else {
            while (trimmed.endsWith("/")) {
                trimmed = trimmed.substring(0, trimmed.length() - 1);
            }
            this.baseUri = URI.create(trimmed);
        }
        this.controlToken = controlToken == null ? "" : controlToken.trim();
        this.http = http;
        this.timeout = timeout;
    }

    /**
     * Answers Billing's access decision for {@code subjectId} on
     * {@code workspaceId}.
     *
     * @return the grant when the subject is an active member; empty when the
     *     workspace does not exist or the subject is not an active member
     */
    public Optional<WorkspaceGrant> findAccess(String subjectId, long workspaceId) {
        if (workspaceId <= 0 || subjectId == null || subjectId.isBlank()) {
            return Optional.empty();
        }
        if (baseUri == null || controlToken.isEmpty()) {
            throw new WorkspaceAuthorityUnavailableException(
                    "Billing workspace authority is not configured");
        }
        HttpRequest request;
        try {
            request = HttpRequest.newBuilder(
                            URI.create(baseUri + "/ai/workspaces/" + workspaceId + "/access"))
                    .timeout(timeout)
                    .header("Accept", "application/json")
                    .header("X-Control-Token", controlToken)
                    .header("X-Market-Subject", subjectId)
                    .GET()
                    .build();
        } catch (IllegalArgumentException invalid) {
            throw new WorkspaceAuthorityUnavailableException(
                    "workspace authorization request is invalid", invalid);
        }
        HttpResponse<String> response;
        try {
            response = http.send(request, HttpResponse.BodyHandlers.ofString());
        } catch (InterruptedException interrupted) {
            Thread.currentThread().interrupt();
            throw new WorkspaceAuthorityUnavailableException(
                    "workspace authorization was interrupted", interrupted);
        } catch (IOException failure) {
            throw new WorkspaceAuthorityUnavailableException(
                    "Billing workspace authority is unreachable", failure);
        }
        int status = response.statusCode();
        if (status == 403 || status == 404) {
            return Optional.empty();
        }
        if (status != 200) {
            throw new WorkspaceAuthorityUnavailableException(
                    "Billing workspace authority answered HTTP " + status);
        }
        try {
            JsonNode root = JSON.readTree(response.body());
            if (root == null || !root.isObject()) {
                throw new WorkspaceAuthorityUnavailableException(
                        "Billing workspace authority returned a malformed access record");
            }
            long answeredId = root.path("workspace_id").asLong(-1L);
            String role = root.path("role").asText("");
            String kind = root.path("kind").asText("");
            if (answeredId != workspaceId || role.isEmpty()
                    || !("PERSONAL".equals(kind) || "ORGANIZATION".equals(kind))) {
                throw new WorkspaceAuthorityUnavailableException(
                        "Billing workspace authority returned a malformed access record");
            }
            return Optional.of(new WorkspaceGrant(answeredId, role, kind));
        } catch (IOException broken) {
            throw new WorkspaceAuthorityUnavailableException(
                    "Billing workspace authority returned an unreadable access record", broken);
        }
    }
}
