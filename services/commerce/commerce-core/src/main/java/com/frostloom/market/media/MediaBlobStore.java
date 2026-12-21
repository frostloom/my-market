package com.frostloom.market.media;

/** Byte storage for media objects, independent of metadata persistence. */
public interface MediaBlobStore {

    void put(String id, byte[] bytes);

    byte[] get(String id);

    void delete(String id);
}
