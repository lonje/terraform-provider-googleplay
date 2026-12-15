// Copyright (c) MathGaps
// SPDX-License-Identifier: MPL-2.0

package play

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"

	"google.golang.org/api/androidpublisher/v3"
	"google.golang.org/api/googleapi"
)

// lockPackage takes the edit lock of one app and returns its unlock function.
func (c *Client) lockPackage(packageName string) func() {
	value, _ := c.editLocks.LoadOrStore(packageName, &sync.Mutex{})
	mutex, _ := value.(*sync.Mutex)
	mutex.Lock()

	return mutex.Unlock
}

// ReadEdit runs fn with the id of an edit of the app, for calls that only
// read. fn must not change anything in the edit.
//
// Google Play limits how many edits a developer account may open in a day,
// and a plan reads every resource of every app. So the first read of an app
// opens an edit and the later reads of the same app, for the life of the
// provider process, reuse it: a plan costs one edit per app, however many
// resources it refreshes. The edit is never committed. It is not deleted
// either, because the provider has no hook that runs when it shuts down: it
// is left for Play to expire, which Play does with every edit nobody commits.
//
// When Play no longer knows the reused edit (it expired, was deleted, or a
// commit made elsewhere invalidated it), the edit is forgotten, a new one is
// opened and fn runs once more. A CommitEdit of the app forgets it as well,
// so a read after a change sees the change.
func (c *Client) ReadEdit(ctx context.Context, packageName string, fn func(editID string) error) error {
	defer c.lockPackage(packageName)()

	editID, reused, err := c.readEditID(ctx, packageName)
	if err != nil {
		return err
	}

	err = fn(editID)
	if err == nil || !reused || !c.isStaleEdit(ctx, packageName, editID, err) {
		return err
	}

	c.readEdits.Delete(packageName)
	editID, _, err = c.readEditID(ctx, packageName)
	if err != nil {
		return err
	}

	return fn(editID)
}

// readEditID returns the cached read edit of the app, or opens and caches a
// new one; reused tells which. The caller holds the app's edit lock.
func (c *Client) readEditID(ctx context.Context, packageName string) (editID string, reused bool, err error) {
	if value, ok := c.readEdits.Load(packageName); ok {
		id, _ := value.(string)

		return id, true, nil
	}

	edit, err := c.Service.Edits.Insert(packageName, &androidpublisher.AppEdit{}).Context(ctx).Do()
	if err != nil {
		return "", false, err
	}
	c.readEdits.Store(packageName, edit.Id)

	return edit.Id, false, nil
}

// staleEditReasons are the error reasons with which the API refuses an edit
// that is gone.
var staleEditReasons = []string{"editExpired", "editDeleted", "editNotFound", "editAlreadyCommitted"}

// staleEditPhrases are what the API's messages say about an edit that is
// gone, as in "This Edit has been deleted or is no longer valid", "This Edit
// has expired" or "This Edit has already been committed". They count only in
// a message that mentions an edit.
var staleEditPhrases = []string{"deleted", "expired", "no longer valid", "not found", "already been committed"}

// isStaleEdit reports whether err, returned by a call made in the reused
// edit editID, means that the edit itself is gone rather than what the call
// asked for.
//
// A 410 always does. A 400 or 404 does when it is about the edit: a reason
// that names the edit, or a message that mentions an edit and says it is
// gone. Any other 404 may only say that the thing read does not exist (a
// track or a listing), which a read is there to find out; whether the edit
// is still alive is then asked with edits.get, which opens no edit.
func (c *Client) isStaleEdit(ctx context.Context, packageName, editID string, err error) bool {
	code := StatusCode(err)
	switch code {
	case http.StatusGone:
		return true
	case http.StatusBadRequest, http.StatusNotFound:
	default:
		return false
	}

	if mentionsStaleEdit(err) {
		return true
	}
	if code != http.StatusNotFound {
		return false
	}

	_, getErr := c.Service.Edits.Get(packageName, editID).Context(ctx).Do()
	switch StatusCode(getErr) {
	case http.StatusBadRequest, http.StatusNotFound, http.StatusGone:
		return true
	}

	return false
}

// mentionsStaleEdit reports whether an API error says that an edit is gone.
func mentionsStaleEdit(err error) bool {
	var apiErr *googleapi.Error
	if !errors.As(err, &apiErr) {
		return false
	}

	messages := []string{apiErr.Message}
	for _, item := range apiErr.Errors {
		for _, reason := range staleEditReasons {
			if strings.EqualFold(item.Reason, reason) {
				return true
			}
		}
		messages = append(messages, item.Message)
	}

	for _, message := range messages {
		message = strings.ToLower(message)
		if !strings.Contains(message, "edit") {
			continue
		}
		for _, phrase := range staleEditPhrases {
			if strings.Contains(message, phrase) {
				return true
			}
		}
	}

	return false
}

// CommitEdit opens an edit of the app, runs fn with its id and commits the
// edit. When fn or the commit fails the edit is deleted instead. Every call
// opens an edit of its own, which counts against Google Play's daily limit:
// Terraform applies resources one by one, so each change costs one edit.
//
// Some apps refuse a commit that would send their changes for review
// automatically (an app with managed publishing, or one whose earlier changes
// were rejected) and tell the caller to commit with changesNotSentForReview.
// The commit is then retried once with it set: the changes are saved, and are
// sent for review from Play Console.
func (c *Client) CommitEdit(ctx context.Context, packageName string, fn func(editID string) error) error {
	defer c.lockPackage(packageName)()

	edit, err := c.Service.Edits.Insert(packageName, &androidpublisher.AppEdit{}).Context(ctx).Do()
	if err != nil {
		return err
	}

	// An edit left open lingers until it expires. The delete is best effort and
	// deliberately ignores the caller's cancellation, and its own failure: the
	// error worth reporting is the one that led here.
	discard := func() {
		_ = c.Service.Edits.Delete(packageName, edit.Id).Context(context.WithoutCancel(ctx)).Do()
	}

	if err := fn(edit.Id); err != nil {
		discard()

		return err
	}

	// Once a commit has been sent, the app's reused read edit shows what was
	// there before it, and Play invalidates it anyway: the next read opens a
	// new one.
	c.readEdits.Delete(packageName)

	_, err = c.Service.Edits.Commit(packageName, edit.Id).Context(ctx).Do()
	if mustNotSendForReview(err) {
		_, err = c.Service.Edits.Commit(packageName, edit.Id).ChangesNotSentForReview(true).Context(ctx).Do()
	}
	if err != nil {
		discard()

		return err
	}

	return nil
}

// mustNotSendForReview reports whether a commit failed because the app's
// changes cannot be sent for review automatically. The API answers such a
// commit with a 400 whose message asks for the changesNotSentForReview query
// parameter.
func mustNotSendForReview(err error) bool {
	return StatusCode(err) == http.StatusBadRequest && strings.Contains(ErrorDetail(err), "changesNotSentForReview")
}
