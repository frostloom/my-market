package com.frostloom.market.messaging;

/**
 * Whether an attachment reference belongs to this conversation's authorized
 * scope.
 *
 * <p>A reference is an opaque id into an authorized store, never a URL the
 * sender controls; a message may not point at content the conversation is not
 * allowed to read.
 */
public interface AttachmentScope {

    boolean allows(long conversationId, String attachmentRef);
}
