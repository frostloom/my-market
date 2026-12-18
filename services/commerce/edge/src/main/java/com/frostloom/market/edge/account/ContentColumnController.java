package com.frostloom.market.edge.account;

import com.frostloom.market.catalog.CatalogRepository;
import com.frostloom.market.content.ContentColumnRepository;
import com.frostloom.market.content.ContentColumnRepository.Column;
import com.frostloom.market.content.ContentProductReader;
import com.frostloom.market.content.ContentProductReader.ProductCard;
import com.frostloom.market.merchant.ForbiddenException;
import com.frostloom.market.security.PrincipalContext;
import java.util.ArrayList;
import java.util.List;
import java.util.NoSuchElementException;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.HttpStatus;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.DeleteMapping;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.PutMapping;
import org.springframework.web.bind.annotation.RequestBody;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RestController;

/** Storefront columns: public published read plus operator management. */
@RestController
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
@RequestMapping("/api/content")
public class ContentColumnController {

    private final ContentColumnRepository columns;
    private final ContentProductReader products;
    private final CatalogRepository catalog;

    public ContentColumnController(ContentColumnRepository columns, ContentProductReader products,
            CatalogRepository catalog) {
        this.columns = columns;
        this.products = products;
        this.catalog = catalog;
    }

    /** Published columns with their currently published product cards. */
    @GetMapping("/columns")
    public ResponseEntity<List<PublishedColumnView>> publishedColumns() {
        return ResponseEntity.ok(columns.columns(true).stream().map(column -> {
            List<Long> ids = columns.productIds(column.columnId());
            return new PublishedColumnView(column.columnId(), column.name(), column.slug(),
                    column.description(), column.position(), products.cards(ids));
        }).toList());
    }

    @GetMapping("/admin/columns")
    public ResponseEntity<List<ColumnView>> adminColumns(PrincipalContext principal) {
        requireOperator(principal);
        return ResponseEntity.ok(columns.columns(false).stream().map(this::view).toList());
    }

    @PostMapping("/admin/columns")
    public ResponseEntity<ColumnView> create(PrincipalContext principal,
            @RequestBody CreateColumnRequest request) {
        requireOperator(principal);
        String status = request.status() == null || request.status().isBlank()
                ? "DRAFT" : request.status().trim();
        Column created = columns.create(new ContentColumnRepository.CreateColumn(request.name(),
                request.slug(), request.description(), request.position() == null ? 0 : request.position(),
                status));
        return ResponseEntity.status(HttpStatus.CREATED).body(view(created));
    }

    @PutMapping("/admin/columns/{columnId}")
    public ResponseEntity<ColumnView> update(PrincipalContext principal,
            @PathVariable long columnId, @RequestBody UpdateColumnRequest request) {
        requireOperator(principal);
        Column updated = columns.update(columnId,
                new ContentColumnRepository.UpdateColumn(request.name(), request.slug(),
                        request.description(), request.position() == null ? 0 : request.position()),
                request.expectedVersion() == null ? 0L : request.expectedVersion());
        return ResponseEntity.ok(view(updated));
    }

    @PostMapping("/admin/columns/{columnId}/status")
    public ResponseEntity<ColumnView> status(PrincipalContext principal,
            @PathVariable long columnId, @RequestBody StatusRequest request) {
        requireOperator(principal);
        Column updated = columns.changeStatus(columnId, request.status(),
                request.expectedVersion() == null ? 0L : request.expectedVersion());
        return ResponseEntity.ok(view(updated));
    }

    @PostMapping("/admin/columns/{columnId}/products")
    public ResponseEntity<ColumnView> assign(PrincipalContext principal,
            @PathVariable long columnId, @RequestBody AssignRequest request) {
        requireOperator(principal);
        if (catalog.findById(request.productId()).isEmpty()) {
            throw new NoSuchElementException("unknown product " + request.productId());
        }
        Column column = columns.assignProduct(columnId, request.productId(),
                request.position() == null ? 0 : request.position());
        return ResponseEntity.ok(view(column));
    }

    @DeleteMapping("/admin/columns/{columnId}/products/{productId}")
    public ResponseEntity<ColumnView> remove(PrincipalContext principal,
            @PathVariable long columnId, @PathVariable long productId) {
        requireOperator(principal);
        columns.removeProduct(columnId, productId);
        return ResponseEntity.ok(view(columns.find(columnId).orElseThrow()));
    }

    private ColumnView view(Column column) {
        return new ColumnView(column.columnId(), column.name(), column.slug(),
                column.description(), column.position(), column.status(), column.version(),
                columns.productIds(column.columnId()));
    }

    private static void requireOperator(PrincipalContext principal) {
        if (!principal.roleSet().contains("platform-operator")
                && !principal.roleSet().contains("admin")) {
            throw new ForbiddenException(principal.subjectId()
                    + " is not a platform operator; only an operator may manage columns");
        }
    }

    public record CreateColumnRequest(String name, String slug, String description, Integer position,
            String status) {
    }

    public record UpdateColumnRequest(String name, String slug, String description, Integer position,
            Long expectedVersion) {
    }

    public record StatusRequest(String status, Long expectedVersion) {
    }

    public record AssignRequest(long productId, Integer position) {
    }

    public record ColumnView(long columnId, String name, String slug, String description,
            int position, String status, long version, List<Long> productIds) {
    }

    public record PublishedColumnView(long columnId, String name, String slug, String description,
            int position, List<ProductCard> products) {
    }
}
