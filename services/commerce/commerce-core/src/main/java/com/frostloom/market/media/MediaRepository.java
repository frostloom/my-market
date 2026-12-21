package com.frostloom.market.media;

import java.util.Optional;

/** Persistence port for uploaded media. */
public interface MediaRepository {

    void save(MediaObject object);

    Optional<MediaObject> find(String id);
}
