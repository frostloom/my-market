package com.frostloom.market.content;

import java.util.List;
import java.util.Optional;

/** Storefront columns and their ordered product assignments. */
public interface ContentColumnRepository {

    List<Column> columns(boolean publishedOnly);

    Optional<Column> find(long columnId);

    Column create(CreateColumn command);

    Column update(long columnId, UpdateColumn command, long expectedVersion);

    Column changeStatus(long columnId, String status, long expectedVersion);

    Column assignProduct(long columnId, long productId, int position);

    void removeProduct(long columnId, long productId);

    List<Long> productIds(long columnId);

    record Column(long columnId, String name, String slug, String description, int position,
            String status, long version) {
    }

    record CreateColumn(String name, String slug, String description, int position,
            String status) {
    }

    record UpdateColumn(String name, String slug, String description, int position) {
    }
}
