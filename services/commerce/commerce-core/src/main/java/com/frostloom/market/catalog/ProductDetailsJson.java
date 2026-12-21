package com.frostloom.market.catalog;

import com.fasterxml.jackson.core.JsonProcessingException;
import com.fasterxml.jackson.core.type.TypeReference;
import com.fasterxml.jackson.databind.ObjectMapper;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;

/** JSON round-trip for a product's gallery URLs and key/value attributes. */
public final class ProductDetailsJson {

    private static final ObjectMapper JSON = new ObjectMapper();
    private static final TypeReference<List<String>> IMAGES = new TypeReference<>() { };
    private static final TypeReference<Map<String, String>> ATTRIBUTES = new TypeReference<>() { };

    private ProductDetailsJson() {
    }

    public static String encodeImages(List<String> images) {
        try {
            return JSON.writeValueAsString(images == null ? List.of() : images);
        } catch (JsonProcessingException failure) {
            throw new IllegalStateException("product images could not be encoded", failure);
        }
    }

    public static List<String> decodeImages(String raw) {
        if (raw == null || raw.isBlank()) {
            return List.of();
        }
        try {
            List<String> images = JSON.readValue(raw, IMAGES);
            return images == null ? List.of() : List.copyOf(images);
        } catch (JsonProcessingException invalid) {
            throw new IllegalStateException("stored product images are not valid JSON", invalid);
        }
    }

    public static String encodeAttributes(Map<String, String> attributes) {
        try {
            return JSON.writeValueAsString(attributes == null ? Map.of() : attributes);
        } catch (JsonProcessingException failure) {
            throw new IllegalStateException("product attributes could not be encoded", failure);
        }
    }

    public static Map<String, String> decodeAttributes(String raw) {
        if (raw == null || raw.isBlank()) {
            return Map.of();
        }
        try {
            Map<String, String> attributes = JSON.readValue(raw, ATTRIBUTES);
            return attributes == null ? Map.of() : new LinkedHashMap<>(attributes);
        } catch (JsonProcessingException invalid) {
            throw new IllegalStateException("stored product attributes are not valid JSON", invalid);
        }
    }
}
