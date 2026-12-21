package com.frostloom.market.trade.web;

import com.frostloom.market.security.PrincipalContext;
import com.frostloom.market.trade.aftersale.AfterSaleQueue;
import com.frostloom.market.trade.checkout.ForbiddenException;
import java.util.List;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RequestParam;
import org.springframework.web.bind.annotation.RestController;

/**
 * The platform's after-sale queue.
 *
 * <p>A buyer's request that no merchant has answered, and an approved refund
 * the channel has not paid, are both invisible from every other screen: the
 * merchant sees only their own shop, and the buyer sees only their own request.
 * This is the read that makes a stuck dispute visible to the platform.
 *
 * <p>Operators only. The role comes from the verified principal; a merchant
 * asking for this queue is refused rather than shown every shop's disputes.
 */
@RestController
// Gated on the datasource, like the other Trade controllers: without one there
// is no queue bean, and a controller that required one would fail the context.
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
@RequestMapping("/api/after-sales")
public class AfterSaleQueueController {

    private final AfterSaleQueue queue;

    public AfterSaleQueueController(AfterSaleQueue queue) {
        this.queue = queue;
    }

    /**
     * The open requests.
     *
     * <p>Without a state it is every open request — REQUESTED, REFUNDING and
     * REFUND_UNKNOWN. A finished request is a result, not work.
     */
    @GetMapping("/queue")
    public ResponseEntity<List<EntryView>> queue(PrincipalContext principal,
            @RequestParam(required = false) String state,
            @RequestParam(defaultValue = "100") int limit) {
        requireOperator(principal);
        return ResponseEntity.ok(queue.open(state, limit).stream()
                .map(EntryView::of).toList());
    }

    /** A request as an operator sees it. */
    public record EntryView(long requestId, long lineId, long shopId, String subjectId,
            String productName, int quantity, long refundCents, String reason, String status,
            long version, long generation, String createdAt, List<String> evidenceRefs) {

        public EntryView(long requestId, long lineId, long shopId, String subjectId,
                String productName, int quantity, long refundCents, String reason, String status,
                long version, long generation, String createdAt) {
            this(requestId, lineId, shopId, subjectId, productName, quantity, refundCents, reason,
                    status, version, generation, createdAt, List.of());
        }

        static EntryView of(AfterSaleQueue.Entry entry) {
            return new EntryView(entry.requestId(), entry.lineId(), entry.shopId(),
                    entry.subjectId(), entry.productName(), entry.quantity(),
                    entry.refundCents(), entry.reason(), entry.status(), entry.version(),
                    entry.generation(), entry.createdAt(), entry.evidenceRefs());
        }
    }

    /**
     * The same role check the refund endpoint makes.
     *
     * <p>Kept here rather than in the service because the queue has no actor
     * beyond "may this caller see every shop's disputes".
     */
    private static void requireOperator(PrincipalContext principal) {
        if (!principal.roleSet().contains("platform-operator")
                && !principal.roleSet().contains("admin")) {
            throw new ForbiddenException(principal.subjectId()
                    + " is not a platform operator; only an operator may read the after-sale queue");
        }
    }
}
