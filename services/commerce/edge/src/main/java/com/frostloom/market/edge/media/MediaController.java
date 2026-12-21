package com.frostloom.market.edge.media;

import com.frostloom.market.media.MediaObject;
import com.frostloom.market.media.MediaRepository;
import com.frostloom.market.security.PrincipalContext;
import java.io.IOException;
import java.time.Duration;
import java.util.Locale;
import java.util.NoSuchElementException;
import java.util.Set;
import java.util.UUID;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.CacheControl;
import org.springframework.http.HttpStatus;
import org.springframework.http.MediaType;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RequestParam;
import org.springframework.web.bind.annotation.RestController;
import org.springframework.web.multipart.MultipartFile;

/**
 * Upload and read media referenced by profiles, products, reviews and after-sale
 * evidence.
 *
 * <p>Uploads require a verified principal and accept only bounded raster images.
 * Reads are public by opaque capability id because an {@code <img>} tag cannot
 * attach an Authorization header; the id is random and not enumerable.
 */
@RestController
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
@RequestMapping("/api/media")
public class MediaController {

    public static final long MAX_BYTES = 2L * 1024 * 1024;
    private static final Set<String> ALLOWED_TYPES =
            Set.of("image/png", "image/jpeg", "image/webp", "image/gif");

    private final MediaRepository media;

    public MediaController(MediaRepository media) {
        this.media = media;
    }

    @PostMapping(consumes = MediaType.MULTIPART_FORM_DATA_VALUE)
    public ResponseEntity<MediaView> upload(PrincipalContext principal,
            @RequestParam("file") MultipartFile file) throws IOException {
        if (file == null || file.isEmpty()) {
            throw new IllegalArgumentException("an image file is required");
        }
        if (file.getSize() > MAX_BYTES) {
            throw new IllegalArgumentException("image must be at most 2 MiB");
        }
        String contentType = normalizeType(file.getContentType());
        if (!ALLOWED_TYPES.contains(contentType)) {
            throw new IllegalArgumentException(
                    "only PNG, JPEG, WebP or GIF images are accepted");
        }
        byte[] bytes = file.getBytes();
        if (bytes.length == 0 || !looksLike(contentType, bytes)) {
            throw new IllegalArgumentException("file content does not match its image type");
        }
        String id = UUID.randomUUID().toString();
        media.save(new MediaObject(id, principal.subjectId(), contentType, bytes.length, bytes));
        return ResponseEntity.status(HttpStatus.CREATED)
                .body(new MediaView(id, "/api/media/" + id, contentType, bytes.length));
    }

    @GetMapping("/{id}")
    public ResponseEntity<byte[]> read(@PathVariable String id) {
        if (id == null || id.length() > 64) {
            throw new IllegalArgumentException("invalid media id");
        }
        MediaObject object = media.find(id)
                .orElseThrow(() -> new NoSuchElementException("no media " + id));
        return ResponseEntity.ok()
                .contentType(MediaType.parseMediaType(object.contentType()))
                .cacheControl(CacheControl.maxAge(Duration.ofDays(365)).cachePublic())
                .body(object.bytes());
    }

    private static String normalizeType(String raw) {
        if (raw == null) {
            return "";
        }
        String normalized = raw.trim().toLowerCase(Locale.ROOT);
        int semicolon = normalized.indexOf(';');
        return semicolon >= 0 ? normalized.substring(0, semicolon).trim() : normalized;
    }

    private static boolean looksLike(String contentType, byte[] bytes) {
        return switch (contentType) {
            case "image/png" -> bytes.length >= 8 && (bytes[0] & 0xff) == 0x89
                    && bytes[1] == 'P' && bytes[2] == 'N' && bytes[3] == 'G';
            case "image/jpeg" -> bytes.length >= 3 && (bytes[0] & 0xff) == 0xff
                    && (bytes[1] & 0xff) == 0xd8 && (bytes[2] & 0xff) == 0xff;
            case "image/gif" -> bytes.length >= 6 && bytes[0] == 'G' && bytes[1] == 'I'
                    && bytes[2] == 'F' && bytes[3] == '8';
            case "image/webp" -> bytes.length >= 12 && bytes[0] == 'R' && bytes[1] == 'I'
                    && bytes[2] == 'F' && bytes[3] == 'F' && bytes[8] == 'W' && bytes[9] == 'E'
                    && bytes[10] == 'B' && bytes[11] == 'P';
            default -> false;
        };
    }

    /** The stored object's URL and metadata. */
    public record MediaView(String id, String url, String contentType, long sizeBytes) {
    }
}
