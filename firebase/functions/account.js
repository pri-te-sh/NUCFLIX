// Account functions for the phone apps.
//
// demoSignIn: "Try the demo" on the sign-in screen. Makes a fresh guest account that already has a profile and
// the public demo line (see demo-line.js), and returns a custom sign-in token for it. Each tap gets its own
// account, so guests never see each other's profiles or history. Signing out of a guest account deletes it.
//
// deleteAccount: deletes the caller's whole household (profiles, lines, history, paired TVs, AI caches) and
// their sign-in. Runs here with admin rights so it doesn't need a recent sign-in and can't leave half a
// household behind if the phone loses its connection.

import { onCall, HttpsError } from 'firebase-functions/v2/https';
import { logger } from 'firebase-functions';
import { getAuth } from 'firebase-admin/auth';
import { getFirestore, FieldValue } from 'firebase-admin/firestore';
import { randomUUID } from 'node:crypto';

const accountOptions = { region: 'us-central1', memory: '256MiB', timeoutSeconds: 60, maxInstances: 5, invoker: 'public' };

const DEMO_PREFIX = 'demo-';

/** Where the demo line answers: the deployed function, or the local emulator. */
function demoLineURL() {
  const project = process.env.GCLOUD_PROJECT || JSON.parse(process.env.FIREBASE_CONFIG || '{}').projectId;
  if (process.env.FUNCTIONS_EMULATOR === 'true') return `http://127.0.0.1:5001/${project}/us-central1/demoLine`;
  return `https://us-central1-${project}.cloudfunctions.net/demoLine`;
}

export const demoSignIn = onCall(accountOptions, async request => {
  // Only from a signed-out app: either no Firebase user yet, or the anonymous one used for TV/device codes.
  const provider = request.auth?.token.firebase?.sign_in_provider;
  if (request.auth && provider !== 'anonymous') {
    throw new HttpsError('failed-precondition', 'Sign out first to try the demo.');
  }
  const db = getFirestore();
  const uid = DEMO_PREFIX + randomUUID();
  await getAuth().createUser({ uid, displayName: 'Guest' });

  const user = db.doc(`users/${uid}`);
  const profile = user.collection('profiles').doc();
  const line = user.collection('lines').doc();
  const now = FieldValue.serverTimestamp();
  const batch = db.batch();
  batch.set(user, { name: 'Guest', createdAt: now, updatedAt: now });
  batch.set(profile, {
    name: 'Guest', avatar: 'red', kids: false, order: 0, prefs: { autoplayNext: true },
    createdAt: now, updatedAt: now
  });
  batch.set(line, {
    name: 'Couchflix Demo', serverURL: demoLineURL(), username: 'demo', password: 'demo',
    createdAt: now, updatedAt: now
  });
  await batch.commit();

  const token = await getAuth().createCustomToken(uid, { demo: true });
  logger.info('demo account created', { uid });
  return { token, uid, profileId: profile.id, lineId: line.id };
});

export const deleteAccount = onCall(accountOptions, async request => {
  const auth = request.auth;
  if (!auth) throw new HttpsError('unauthenticated', 'Sign in first.');
  if (auth.token.firebase?.sign_in_provider === 'anonymous') {
    throw new HttpsError('permission-denied', 'Only the account itself can be deleted.');
  }
  const db = getFirestore();
  const uid = auth.uid;
  const userRef = db.doc(`users/${uid}`);

  // Paired TVs are anonymous users that only existed to watch this household.
  const members = await userRef.collection('members').get();
  await db.recursiveDelete(userRef);
  await db.doc(`aiUsage/${uid}`).delete().catch(() => {});
  const openCodes = await db.collection('deviceSignIn').where('ownerUid', '==', uid).get();
  if (!openCodes.empty) {
    const batch = db.batch();
    openCodes.docs.forEach(d => batch.delete(d.ref));
    await batch.commit();
  }
  await Promise.all(members.docs.map(m => getAuth().deleteUser(m.id).catch(() => {})));
  await getAuth().deleteUser(uid);
  logger.info('account deleted', { uid, demo: uid.startsWith(DEMO_PREFIX), tvs: members.size });
  return { deleted: true };
});
