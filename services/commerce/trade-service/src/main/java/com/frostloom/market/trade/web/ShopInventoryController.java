package com.frostloom.market.trade.web;

import com.frostloom.market.merchant.ShopMembershipService;
import com.frostloom.market.merchant.ShopPermission;
import com.frostloom.market.security.PrincipalContext;
import com.frostloom.market.trade.checkout.ForbiddenException;
import com.frostloom.market.trade.inventory.ShopInventoryReader;
import com.frostloom.market.trade.inventory.ShopInventoryReader.MovementRow;
import com.frostloom.market.trade.inventory.ShopInventoryReader.StockRow;
import com.frostloom.market.trade.inventory.ShopStockWriter;
import java.util.List;
import java.util.NoSuchElementException;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestBody;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RequestParam;
import org.springframework.web.bind.annotation.RestController;

/** Merchant stock visibility and stock-in, scoped by shop membership. */
@RestController
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
@RequestMapping("/api/shops/{shopId}/inventory")
public class ShopInventoryController {

    private final ShopInventoryReader inventory;
    private final ShopStockWriter stockWriter;
    private final ShopMembershipService memberships;

    public ShopInventoryController(ShopInventoryReader inventory, ShopStockWriter stockWriter,
            ShopMembershipService memberships) {
        this.inventory = inventory;
        this.stockWriter = stockWriter;
        this.memberships = memberships;
    }

    @GetMapping
    public ResponseEntity<List<StockRow>> list(PrincipalContext principal,
            @PathVariable long shopId) {
        requireMember(principal, shopId);
        return ResponseEntity.ok(inventory.stockForShop(shopId));
    }

    @GetMapping("/{skuId}/movements")
    public ResponseEntity<List<MovementRow>> movements(PrincipalContext principal,
            @PathVariable long shopId, @PathVariable long skuId,
            @RequestParam(defaultValue = "100") int limit) {
        requireMember(principal, shopId);
        requireSku(shopId, skuId);
        return ResponseEntity.ok(inventory.movements(shopId, skuId, limit));
    }

    @PostMapping("/{skuId}/stock-in")
    public ResponseEntity<StockRow> stockIn(PrincipalContext principal,
            @PathVariable long shopId, @PathVariable long skuId,
            @RequestBody StockInRequest request) {
        requireMember(principal, shopId);
        requireSku(shopId, skuId);
        if (request.quantity() <= 0) {
            throw new IllegalArgumentException("quantity must be positive");
        }
        if (request.idemKey() == null || request.idemKey().isBlank()) {
            throw new IllegalArgumentException("idemKey is required");
        }
        stockWriter.stockIn(skuId, request.quantity(),
                request.reason() == null ? "" : request.reason().trim(), request.idemKey().trim());
        return ResponseEntity.ok(inventory.stockForSku(shopId, skuId).orElseThrow());
    }

    private void requireMember(PrincipalContext principal, long shopId) {
        if (!memberships.authorize(principal.subjectId(), shopId, ShopPermission.MANAGE_PRODUCTS)
                .allowed()) {
            throw new ForbiddenException(
                    principal.subjectId() + " may not manage stock for shop " + shopId);
        }
    }

    private void requireSku(long shopId, long skuId) {
        if (inventory.stockForSku(shopId, skuId).isEmpty()) {
            throw new NoSuchElementException(
                    "sku " + skuId + " does not belong to shop " + shopId);
        }
    }

    public record StockInRequest(long quantity, String reason, String idemKey) {
    }
}
