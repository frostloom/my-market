package com.frostloom.market.governance;

/**
 * Captures an immutable reference to the reported content.
 *
 * <p>The snapshot is taken when the report is submitted, against the content
 * version the reporter saw. Adjudicating against the live row would let an
 * edit after the report change what the adjudicator is judging.
 */
public interface EvidenceStore {

    String snapshot(String targetType, long targetId, long contentVersion);

    /** The shop that owns the reported content; derived from the target row. */
    long shopIdFor(String targetType, long targetId);

    /**
     * The evidence content an operator reads when adjudicating. Implementations
     * that only capture references may return null.
     */
    default EvidenceContent content(String targetType, long targetId) {
        return null;
    }

    record EvidenceContent(String targetType, long targetId, String content,
            java.util.Map<String, Object> attributes) {
    }
}
