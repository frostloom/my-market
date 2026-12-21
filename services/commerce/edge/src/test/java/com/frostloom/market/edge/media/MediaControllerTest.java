package com.frostloom.market.edge.media;

import static org.junit.jupiter.api.Assertions.assertArrayEquals;
import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.media.MediaObject;
import com.frostloom.market.media.MediaRepository;
import com.frostloom.market.security.PrincipalContext;
import java.time.Instant;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.NoSuchElementException;
import java.util.Optional;
import org.junit.jupiter.api.Test;
import org.springframework.http.HttpStatus;
import org.springframework.mock.web.MockMultipartFile;

/**
 * Media upload accepts only verified, bounded raster images and serves them
 * back byte-for-byte through an opaque capability URL.
 */
class MediaControllerTest {

    private static final byte[] PNG = new byte[] {
            (byte) 0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0, 0, 0, 0
    };

    private final InMemoryMediaRepository repository = new InMemoryMediaRepository();
    private final MediaController controller = new MediaController(repository);
    private final PrincipalContext principal = new PrincipalContext(
            "buyer-1", "issuer", List.of("customer"), Instant.parse("2027-01-01T00:00:00Z"), false);

    @Test
    void anImageUploadIsStoredWithItsOwnerAndServedBack() throws Exception {
        MockMultipartFile file = new MockMultipartFile("file", "avatar.png", "image/png", PNG);

        var response = controller.upload(principal, file);

        assertEquals(HttpStatus.CREATED, response.getStatusCode());
        String id = response.getBody().id();
        assertEquals("/api/media/" + id, response.getBody().url());
        assertEquals("buyer-1", repository.saved.ownerSubjectId());

        var read = controller.read(id);
        assertEquals("image/png", read.getHeaders().getContentType().toString());
        assertArrayEquals(PNG, read.getBody());
    }

    @Test
    void aFileWhoseMagicBytesDisagreeWithItsTypeIsRefused() {
        MockMultipartFile file = new MockMultipartFile(
                "file", "fake.png", "image/png", "not a png".getBytes());

        assertThrows(IllegalArgumentException.class, () -> controller.upload(principal, file));
        assertTrue(repository.objects.isEmpty());
    }

    @Test
    void aDisallowedTypeIsRefused() {
        MockMultipartFile file = new MockMultipartFile(
                "file", "page.html", "text/html", "<script>".getBytes());

        assertThrows(IllegalArgumentException.class, () -> controller.upload(principal, file));
    }

    @Test
    void anOversizedImageIsRefused() {
        byte[] tooLarge = new byte[(int) MediaController.MAX_BYTES + 1];
        System.arraycopy(PNG, 0, tooLarge, 0, PNG.length);
        MockMultipartFile file = new MockMultipartFile("file", "big.png", "image/png", tooLarge);

        assertThrows(IllegalArgumentException.class, () -> controller.upload(principal, file));
    }

    @Test
    void anUnknownIdIsNotFound() {
        assertThrows(NoSuchElementException.class, () -> controller.read("missing"));
    }

    private static final class InMemoryMediaRepository implements MediaRepository {
        private final Map<String, MediaObject> objects = new HashMap<>();
        private MediaObject saved;

        @Override
        public void save(MediaObject object) {
            saved = object;
            objects.put(object.id(), object);
        }

        @Override
        public Optional<MediaObject> find(String id) {
            return Optional.ofNullable(objects.get(id));
        }
    }
}
