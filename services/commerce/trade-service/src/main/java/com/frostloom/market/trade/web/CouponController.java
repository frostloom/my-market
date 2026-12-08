package com.frostloom.market.trade.web;

import com.frostloom.market.marketing.CouponLedgerService;
import com.frostloom.market.marketing.CouponWelfare;
import com.frostloom.market.security.PrincipalContext;
import java.time.Clock;
import java.time.Instant;
import java.util.List;
import java.util.NoSuchElementException;
import java.util.Optional;
import org.springframework.http.HttpStatus;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestBody;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RestController;

/**
 * The buyer's welfare: what may be claimed, what is held, and the claim itself.
 *
 * <p>The buyer is the verified principal in every call. The request type
 * accepts {@code subjectId} only so a client that sends one is not rejected for
 * an unknown property, and it is never read — a body field would let one
 * account claim into, or read, another's welfare.
 *
 * <p>The claim is the only write. It delegates to {@link CouponLedgerService},
 * which owns the rules: the per-subject limit, the template's budget, admission
 * and the idempotency key. The controller adds one thing the ledger cannot see
 * — the template must be one this deployment offers and the buyer may claim —
 * and turns each refusal into a status the page can explain.
 *
 * <p>The read model and the ledger share one clock, so the "expired" the page
 * shows and the "expired" a claim is refused with are the same judgement.
 */
@RestController
// Gated on the same condition as the ledger wiring: without a ledger
// connection there is no read model and no service bean, and a controller that
// required them would fail the context. The datasource key is not enough — a
// process with a trade datasource and no ledger URL must still boot.
@org.springframework.context.annotation.Conditional(
        com.frostloom.market.trade.CouponLedgerConfigured.class)
@RequestMapping("/api/me/coupons")
public class CouponController {

    private final CouponWelfare welfare;
    private final CouponLedgerService ledger;
    private final Clock clock;

    public CouponController(CouponWelfare welfare, CouponLedgerService ledger, Clock clock) {
        this.welfare = welfare;
        this.ledger = ledger;
        this.clock = clock;
    }

    /**
     * The buyer's coupons, and the templates they may still claim.
     *
     * <p>One read, one clock: the list and the offers are answered against the
     * same instant, so a template cannot be offered on the strength of a status
     * this response's own coupon list already contradicts.
     */
    @GetMapping
    public ResponseEntity<WelfareView> list(PrincipalContext principal) {
        Instant now = clock.instant();
        List<CouponView> coupons = welfare.ownedBy(principal.subjectId(), now).stream()
                .map(CouponView::of).toList();
        List<OfferView> offers = welfare.offers(principal.subjectId(), now).stream()
                .map(OfferView::of).toList();
        return ResponseEntity.ok(new WelfareView(coupons, offers));
    }

    /**
     * Claims one instance of a template for the buyer.
     *
     * <p>{@code operationId} is the client's command key and the ledger's claim
     * key: a retried click carries the same one and returns the instance it
     * already claimed. A request without one is refused — a claim whose retry
     * has no identity would take a second coupon on a lost response.
     *
     * <p>The template must be claimable by this subject right now. The page
     * hides the button, but a client can still post, and a refusal with a
     * reason is what tells it why: already held, out of its window, or sold
     * out.
     */
    @PostMapping("/{templateId}/claim")
    public ResponseEntity<CouponView> claim(PrincipalContext principal,
            @PathVariable long templateId, @RequestBody ClaimRequest request) {
        String operationId = request.operationId();
        if (operationId == null || operationId.isBlank()) {
            throw new IllegalArgumentException("a claim needs the client's operation id");
        }
        String subject = principal.subjectId();
        Instant now = clock.instant();
        CouponWelfare.Offer offer = welfare.offers(subject, now).stream()
                .filter(candidate -> candidate.templateId() == templateId)
                .findFirst()
                .orElseThrow(() -> new NoSuchElementException(
                        "no coupon template " + templateId + " is on offer"));
        if (!offer.claimable()) {
            throw new IllegalStateException(offer.claimedBySubject()
                    ? "you already hold all of coupon template " + templateId
                    : "coupon template " + templateId + " cannot be claimed now");
        }
        long instanceId = ledger.claim(subject, templateId, operationId);
        // Read back rather than assume: on a replay the ledger returns an
        // instance that may have moved on since it was claimed, and answering a
        // constant AVAILABLE would show the buyer a coupon that is already spent.
        Optional<CouponWelfare.Owned> stored = welfare.owned(subject, instanceId, clock.instant());
        if (stored.isEmpty()) {
            // The ledger wrote it and the read model cannot see it: a schema or
            // grant fault, not a client one. Refusing loudly beats answering a
            // coupon the buyer's list will never contain.
            throw new IllegalStateException("coupon " + instanceId
                    + " was claimed but cannot be read back");
        }
        return ResponseEntity.status(HttpStatus.CREATED).body(CouponView.of(stored.get()));
    }
    /**
     * A claim command.
     *
     * <p>{@code subjectId} is accepted and ignored; the buyer is the verified
     * principal.
     */
    public record ClaimRequest(String operationId, String subjectId) {
    }

    /** One coupon the buyer holds, in the shape the welfare page declares. */
    public record CouponView(long couponId, String status, String title) {

        static CouponView of(CouponWelfare.Owned owned) {
            return new CouponView(owned.instanceId(), owned.status(), owned.title());
        }
    }

    /**
     * One template the buyer may claim.
     *
     * <p>The page needs both flags: {@code claimable} decides whether a button
     * is drawn, and {@code claimedBySubject} is what the page says instead —
     * "already yours" reads differently from "sold out".
     */
    public record OfferView(long templateId, String title, long discountCents,
            boolean claimedBySubject, boolean claimable) {

        static OfferView of(CouponWelfare.Offer offer) {
            return new OfferView(offer.templateId(), offer.title(), offer.discountCents(),
                    offer.claimedBySubject(), offer.claimable());
        }
    }

    /** The welfare page's one read. */
    public record WelfareView(List<CouponView> coupons, List<OfferView> offers) {
    }
}
