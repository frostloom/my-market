package com.frostloom.market.media;

/** An uploaded image stored as bytes behind an opaque capability id. */
public record MediaObject(String id, String ownerSubjectId, String contentType, long sizeBytes,
        byte[] bytes) {

    public MediaObject {
        bytes = bytes == null ? new byte[0] : bytes.clone();
    }

    @Override
    public byte[] bytes() {
        return bytes.clone();
    }
}
