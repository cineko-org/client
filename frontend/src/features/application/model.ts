import { create } from '@bufbuild/protobuf';
import { CatalogIndexSchema, WebUIStateSchema, type WebUIState } from '../../api/proto';
import type { SignedInUser } from '../../api/desktop';
export { initialApplicationConnection, type ApplicationConnection } from '../../shared/application';

/** The state before the server has answered; it belongs to nobody. */
export const emptyAppState: WebUIState = create(WebUIStateSchema, {
	userId: '',
	catalog: create(CatalogIndexSchema),
});

/** Nobody is known yet, so nothing operator-only is shown. */
export const unknownUser: SignedInUser = { userId: '', displayName: '', operator: false, development: false };

/** The name the shell shows for the signed-in person. */
export function userDisplayName(user: SignedInUser): string {
	return user.displayName.trim() || user.userId;
}

/** Whether the sign-in proxy can sign this person out: it signed them in. */
export function canSignOut(user: SignedInUser): boolean {
	return user.userId !== '' && !user.development;
}
