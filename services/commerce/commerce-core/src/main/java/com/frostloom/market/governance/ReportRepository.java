package com.frostloom.market.governance;

import java.util.Optional;

/** Persistence port for reports. */
public interface ReportRepository {

    Optional<Long> findByCommandKey(String reporter, String targetType, long targetId,
            String reason, String idemKey);

    boolean existsOpenFor(String reporter, String targetType, long targetId, String reason);

    long insert(Report report);

    Optional<Report> find(long reportId);

    boolean move(long reportId, String from, String to);
}
