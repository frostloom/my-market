package com.frostloom.market.trade.web;

import com.frostloom.market.merchant.ShopMembershipService;
import com.frostloom.market.merchant.ShopPermission;
import com.frostloom.market.security.PrincipalContext;
import com.frostloom.market.trade.aftersale.AfterSaleHistory;
import com.frostloom.market.trade.checkout.ForbiddenException;
import java.util.List;
import java.util.NoSuchElementException;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RequestParam;
import org.springframework.web.bind.annotation.RestController;

/**
 * The buyer's and merchant's after-sale history.
 *
 * <p>The platform queue answers "what work is open"; these routes answer "my
 * requests" for a buyer and "my shop's requests" for a merchant, including
 * finished states, newest first.
 *
 * <p>A buyer reads only requests filed under their verified subject. A
 * merchant must be a member of the shop in the path with
 * {@link ShopPermission#VIEW_ORDERS}; a non-member is refused, and a request
 * outside the caller's scope reads as missing rather than confirming the id.
 */
@RestController
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
@RequestMapping("/api")
public class AfterSaleHistoryController {

    private final AfterSaleHistory history;
    private final ShopMembershipService memberships;

    public AfterSaleHistoryController(AfterSaleHistory history,
            ShopMembershipService memberships) {
        this.history = history;
        this.memberships = memberships;
    }

    @GetMapping("/me/after-sales")
    public ResponseEntity<List<EntryView>> mine(PrincipalContext principal,
            @RequestParam(defaultValue = "100") int limit) {
        return ResponseEntity.ok(history.forSubject(principal.subjectId(), limit).stream()
                .map(EntryView::of).toList());
    }

    @GetMapping("/me/after-sales/{requestId}")
    public ResponseEntity<EntryView> myRequest(PrincipalContext principal,
            @PathVariable long requestId) {
        return ResponseEntity.ok(EntryView.of(history
                .findForSubject(requestId, principal.subjectId())
                .orElseThrow(() -> new NoSuchElementException("no after-sale request "
                        + requestId + " for " + principal.subjectId()))));
    }

    @GetMapping("/shops/{shopId}/after-sales")
    public ResponseEntity<List<EntryView>> shopList(PrincipalContext principal,
            @PathVariable long shopId, @RequestParam(defaultValue = "100") int limit) {
        requireMember(principal, shopId);
        return ResponseEntity.ok(history.forShop(shopId, limit).stream()
                .map(EntryView::of).toList());
    }

    @GetMapping("/shops/{shopId}/after-sales/{requestId}")
    public ResponseEntity<EntryView> shopRequest(PrincipalContext principal,
            @PathVariable long shopId, @PathVariable long requestId) {
        requireMember(principal, shopId);
        return ResponseEntity.ok(EntryView.of(history.findForShop(requestId, shopId)
                .orElseThrow(() -> new NoSuchElementException("after-sale request "
                        + requestId + " does not belong to shop " + shopId))));
    }

    private void requireMember(PrincipalContext principal, long shopId) {
        if (!memberships.authorize(principal.subjectId(), shopId, ShopPermission.VIEW_ORDERS)
                .allowed()) {
            throw new ForbiddenException(principal.subjectId()
                    + " may not read shop " + shopId + "'s after-sales");
        }
    }

    /** One after-sale request as its buyer or shop sees it. */
    public record EntryView(long requestId, long lineId, long shopId, String subjectId,
            String productName, int quantity, long refundCents, String reason, String status,
            long version, long generation, String createdAt) {

        static EntryView of(AfterSaleHistory.Entry entry) {
            return new EntryView(entry.requestId(), entry.lineId(), entry.shopId(),
                    entry.subjectId(), entry.productName(), entry.quantity(),
                    entry.refundCents(), entry.reason(), entry.status(), entry.version(),
                    entry.generation(), entry.createdAt());
        }
    }
}
