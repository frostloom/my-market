package com.frostloom.market.governance;

import java.util.List;
import java.util.Optional;

/** Persistence port for reports. */
public interface ReportRepository {

    Optional<Long> findByCommandKey(String reporter, String targetType, long targetId,
            String reason, String idemKey);

    boolean existsOpenFor(String reporter, String targetType, long targetId, String reason);

    long insert(Report report);

    Optional<Report> find(long reportId);

    /** The reporter's own cases, newest first, every status. */
    List<Report> findByReporter(String reporterSubjectId);

    /**
     * Every case that is not closed, newest first — the platform's queue.
     *
     * <p>"Open" is the same predicate {@link #existsOpenFor} uses, so the queue
     * and the duplicate rule cannot disagree about whether a case is finished.
     * A closed case is not work, and an appealed one is: the appeal is what
     * reopens the decision for a second look.
     */
    List<Report> findOpen();

    boolean move(long reportId, String from, String to);
}
