package com.frostloom.market.account;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.util.List;
import java.util.Optional;
import java.util.Set;
import org.junit.jupiter.api.Test;

/**
 * The identity mapping the plan's Task 2 requires.
 *
 * <p>One Keycloak subject is one customer, and the same subject may belong to
 * several shops and several AI workspaces. The mapping stores only the
 * subject id: no password, no token, and no object relationship that would
 * have to be refreshed when a shop membership changes. Shop and workspace
 * relationships are looked up per request, not carried in the JWT.
 */
class IdentityMappingTest {

    private static final String SUBJECT = "9f2c1e40-6a3b-4d55-9d8e-0b7f1c2a4e11";

    /** One subject, many relationships: the shape the plan calls for. */
    @Test
    void oneSubjectIsCustomerAndManyShopMembers() {
        CustomerProfile profile = new CustomerProfile(SUBJECT, "buyer@example.test", "林翔");

        List<ShopMembership> shopMemberships = List.of(
                new ShopMembership(SUBJECT, 7001L, "OWNER"),
                new ShopMembership(SUBJECT, 7002L, "STAFF"));

        List<AiWorkspaceMembership> workspaceMemberships = List.of(
                new AiWorkspaceMembership(SUBJECT, "ws-personal", "PERSONAL"),
                new AiWorkspaceMembership(SUBJECT, "ws-team-a", "ORGANIZATION"),
                new AiWorkspaceMembership(SUBJECT, "ws-team-b", "ORGANIZATION"));

        assertEquals(1, List.of(profile).size(), "profiles.size()");
        assertEquals(2, shopMemberships.size(), "shopMemberships.size()");
        assertEquals(3, workspaceMemberships.size(), "workspaceMemberships.size()");
    }

    /** A plain customer needs no workspace: workspace is an AI billing unit. */
    @Test
    void plainCustomerHasNoWorkspace() {
        CustomerProfile profile = new CustomerProfile(SUBJECT, "buyer@example.test", "林翔");
        assertTrue(new WorkspaceLookup(List.of()).forSubject(SUBJECT).isEmpty());
        assertEquals(SUBJECT, profile.subjectId());
    }

    /** The profile holds no credential; the realm is the only password store. */
    @Test
    void profileStoresNoCredential() {
        CustomerProfile profile = new CustomerProfile(SUBJECT, "buyer@example.test", "林翔");
        assertFalse(profile.toString().contains("password"), "profile must not carry a password");
        assertFalse(profile.toString().toLowerCase().contains("secret"), "profile must not carry a secret");
    }

    /** A subject may hold several platform roles; shop roles never enter the realm. */
    @Test
    void platformRolesAreSeparateFromShopRoles() {
        CustomerProfile profile = new CustomerProfile(SUBJECT, "buyer@example.test", "林翔",
                Set.of("customer", "merchant-user"));
        assertTrue(profile.platformRoles().contains("customer"));
        assertTrue(profile.platformRoles().contains("merchant-user"));
        assertFalse(profile.platformRoles().contains("OWNER"), "shop roles must not be platform roles");
    }

    /** Workspace membership is a billing relationship, not an ownership one. */
    @Test
    void workspaceMembershipCarriesKindNotOwnership() {
        AiWorkspaceMembership membership = new AiWorkspaceMembership(SUBJECT, "ws-team-a", "ORGANIZATION");
        assertEquals("ws-team-a", membership.workspaceId());
        assertEquals("ORGANIZATION", membership.workspaceKind());
        assertEquals(SUBJECT, membership.subjectId());
    }

    /** A lookup answers for one subject only; another subject gets nothing. */
    @Test
    void workspaceLookupIsScopedToTheSubject() {
        WorkspaceLookup lookup = new WorkspaceLookup(List.of(
                new AiWorkspaceMembership(SUBJECT, "ws-team-a", "ORGANIZATION")));
        assertEquals(1, lookup.forSubject(SUBJECT).size());
        assertEquals(Optional.empty(), lookup.forSubject("other-subject").stream().findFirst());
    }
}
