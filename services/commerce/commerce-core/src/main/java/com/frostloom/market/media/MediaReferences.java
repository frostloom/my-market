package com.frostloom.market.media;

import com.fasterxml.jackson.core.JsonProcessingException;
import com.fasterxml.jackson.core.type.TypeReference;
import com.fasterxml.jackson.databind.ObjectMapper;
import java.util.ArrayList;
import java.util.List;

/**
 * Validates and encodes media references stored on domain rows such as review
 * photos and after-sale evidence.
 *
 * <p>References are opaque URLs returned by the media upload endpoint; the same
 * URL rules as product images apply so a submitted field cannot smuggle a
 * {@code javascript:} link into an image tag.
 */
public final class MediaReferences {

    public static final int MAX_REFERENCES = 8;
    private static final int MAX_LENGTH = 512;
    private static final ObjectMapper JSON = new ObjectMapper();
    private static final TypeReference<List<String>> LIST = new TypeReference<>() {
    };

    private MediaReferences() {
    }

    public static List<String> normalize(List<String> raw, int max) {
        if (raw == null || raw.isEmpty()) {
            return List.of();
        }
        if (raw.size() > max) {
            throw new IllegalArgumentException("at most " + max + " media references are allowed");
        }
        List<String> normalized = new ArrayList<>();
        for (String reference : raw) {
            if (reference == null || reference.isBlank()) {
                throw new IllegalArgumentException("media references must not be blank");
            }
            String trimmed = reference.trim();
            boolean allowed = trimmed.startsWith("http://") || trimmed.startsWith("https://")
                    || (trimmed.startsWith("/") && !trimmed.startsWith("//"));
            if (!allowed || trimmed.length() > MAX_LENGTH) {
                throw new IllegalArgumentException(
                        "media reference must be http(s) or a site-relative path of at most "
                                + MAX_LENGTH + " characters");
            }
            normalized.add(trimmed);
        }
        return List.copyOf(normalized);
    }

    public static String encode(List<String> references) {
        try {
            return JSON.writeValueAsString(references == null ? List.of() : references);
        } catch (JsonProcessingException failure) {
            throw new IllegalStateException("media references could not be encoded", failure);
        }
    }

    public static List<String> decode(String raw) {
        if (raw == null || raw.isBlank()) {
            return List.of();
        }
        try {
            List<String> parsed = JSON.readValue(raw, LIST);
            return parsed == null ? List.of() : List.copyOf(parsed);
        } catch (JsonProcessingException invalid) {
            throw new IllegalStateException("stored media references are not valid JSON", invalid);
        }
    }
}
