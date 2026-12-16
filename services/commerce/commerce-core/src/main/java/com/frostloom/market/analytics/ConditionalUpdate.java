package com.frostloom.market.analytics;

import java.util.function.IntSupplier;
import org.springframework.transaction.support.TransactionTemplate;

/**
 * Shared transaction shape for a conditional state update and its fact.
 *
 * <p>The update runs inside the transaction. Only a row-moving update invokes
 * the follow-up that reloads the committed row and records its analytics fact;
 * a zero-row update returns false without side effects.
 */
public final class ConditionalUpdate {

    private ConditionalUpdate() {
    }

    public static boolean record(TransactionTemplate transaction, IntSupplier update,
            Runnable onUpdated) {
        Boolean moved = transaction.execute(status -> {
            if (update.getAsInt() == 0) {
                return false;
            }
            onUpdated.run();
            return true;
        });
        return Boolean.TRUE.equals(moved);
    }
}
