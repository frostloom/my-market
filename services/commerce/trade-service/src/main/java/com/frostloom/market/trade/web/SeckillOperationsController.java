package com.frostloom.market.trade.web;

import com.frostloom.market.merchant.Actor;
import com.frostloom.market.security.PrincipalContext;
import com.frostloom.market.trade.seckill.SeckillOperationsRepository;
import com.frostloom.market.trade.seckill.SeckillOperationsService;
import java.util.List;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestBody;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RequestParam;
import org.springframework.web.bind.annotation.RestController;

/**
 * The platform's seckill campaign view.
 *
 * <p>Go runs the campaign; Trade owns the allocation and the orders it becomes.
 * These reads are that half: what each allocation still has to sell, what
 * reservations became orders, and which commands the consumer refused. The one
 * command ends a campaign and returns its unsold remainder to ordinary stock.
 *
 * <p>Every route is the platform's. The role comes from the verified principal
 * and the service checks it again rather than trusting this class.
 */
@RestController
// Gated on both keys the service needs: Trade's own datasource for the
// campaign and reservation tables, and the core ledger connection for the audit
// store a campaign close writes to. A controller wired with only one of the two
// would fail the context on the other's missing bean. `@ConditionalOnBean` is
// not usable here: on a component-scanned controller it is evaluated before the
// configuration beans are registered, so it silently removes the endpoint even
// when the service exists.
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
@org.springframework.context.annotation.Conditional(
        com.frostloom.market.trade.CouponLedgerConfigured.class)
@RequestMapping("/api/seckill")
public class SeckillOperationsController {

    private final SeckillOperationsService seckill;

    public SeckillOperationsController(SeckillOperationsService seckill) {
        this.seckill = seckill;
    }

    /** Allocations, optionally narrowed to one activity. */
    @GetMapping("/campaigns")
    public ResponseEntity<List<CampaignView>> campaigns(PrincipalContext principal,
            @RequestParam(required = false) Long activityId,
            @RequestParam(defaultValue = "100") int limit) {
        return ResponseEntity.ok(seckill.campaigns(actor(principal), activityId, limit).stream()
                .map(CampaignView::of).toList());
    }

    /** One allocation's reservations, newest first. */
    @GetMapping("/campaigns/{allocationId}/reservations")
    public ResponseEntity<List<ReservationView>> reservations(PrincipalContext principal,
            @PathVariable long allocationId, @RequestParam(defaultValue = "100") int limit) {
        return ResponseEntity.ok(seckill.reservations(actor(principal), allocationId, limit)
                .stream().map(ReservationView::of).toList());
    }

    /** Messages the consumer refused, newest first. */
    @GetMapping("/poison")
    public ResponseEntity<List<PoisonView>> poison(PrincipalContext principal,
            @RequestParam(defaultValue = "100") int limit) {
        return ResponseEntity.ok(seckill.poison(actor(principal), limit).stream()
                .map(PoisonView::of).toList());
    }

    /**
     * Ends a campaign: the allocation's unsold remainder becomes ordinary stock.
     *
     * <p>An allocation that does not exist is a 404; one that belongs to another
     * activity is a 409, because the request was understood and the state
     * refuses it.
     */
    @PostMapping("/campaigns/{allocationId}/close")
    public ResponseEntity<CloseView> close(PrincipalContext principal,
            @PathVariable long allocationId, @RequestBody CloseRequest request) {
        SeckillOperationsService.CloseResult closed =
                seckill.close(actor(principal), allocationId, request.activityId());
        return ResponseEntity.ok(new CloseView(closed.allocationId(), closed.activityId(),
                closed.returnedQuantity(), closed.closedAt().toString()));
    }

    /**
     * The acting identity, derived from the verified token.
     *
     * <p>{@code platformOperator} comes from the realm roles and nowhere else.
     */
    private static Actor actor(PrincipalContext principal) {
        return new Actor(principal.subjectId(), principal.roleSet().contains("platform-operator")
                || principal.roleSet().contains("admin"));
    }

    /** A campaign close names the activity the operator believes it belongs to. */
    public record CloseRequest(long activityId) {
    }

    /**
     * One allocation as the operator sees it.
     *
     * <p>The three counters reconcile: {@code quantity = held + returned +
     * sellable}. They are returned separately so the screen can show the
     * reconciliation rather than one number to trust.
     */
    public record CampaignView(long allocationId, long skuId, Long activityId, String campaignRef,
            long quantity, long held, long returned, long sellable, long reservationCount,
            long releasedCount) {

        static CampaignView of(SeckillOperationsRepository.Campaign campaign) {
            return new CampaignView(campaign.allocationId(), campaign.skuId(),
                    campaign.activityId(), campaign.campaignRef(), campaign.quantity(),
                    campaign.held(), campaign.returned(), campaign.sellable(),
                    campaign.reservationCount(), campaign.releasedCount());
        }
    }

    /** One reservation that became an order. */
    public record ReservationView(long orderId, String reservationId, long allocationId,
            long activityId, long skuId, long quantity, long seckillPriceCents,
            long ordinaryPriceCents, boolean released, String acceptedAt, String releasedAt) {

        static ReservationView of(SeckillOperationsRepository.Reservation reservation) {
            return new ReservationView(reservation.orderId(), reservation.reservationId(),
                    reservation.allocationId(), reservation.activityId(), reservation.skuId(),
                    reservation.quantity(), reservation.seckillPriceCents(),
                    reservation.ordinaryPriceCents(), reservation.released(),
                    reservation.acceptedAt().toString(),
                    reservation.releasedAt() == null ? null : reservation.releasedAt().toString());
        }
    }

    /** One refused message. No raw body: identity, a digest and a reason only. */
    public record PoisonView(long id, String topic, String messageId, String eventId,
            String payloadSha, int payloadLen, String reason, String createdAt) {

        static PoisonView of(SeckillOperationsRepository.PoisonMessage message) {
            return new PoisonView(message.id(), message.topic(), message.messageId(),
                    message.eventId(), message.payloadSha(), message.payloadLen(),
                    message.reason(), message.createdAt().toString());
        }
    }

    /** What a close returned to ordinary stock. */
    public record CloseView(long allocationId, long activityId, long returnedQuantity,
            String closedAt) {
    }
}
