# Storage for Training with a coach

Coach-session videos and voice recordings live in a private Google Cloud
Storage bucket. Phones upload straight to it and play from it through
short-lived signed links the API makes, so files never pass through Vercel
(which refuses request bodies over 4.5 MB) and nothing in the bucket is public.

Live files move to Archive storage 365 days after upload. They still play from
there, at a small charge each time one is opened, and storing them costs about a
tenth. A deleted live file can be restored for 30 days. Files in the dev bucket
delete themselves after 3 days (the dev site then shows the talk without its
video), so testing never builds up storage.

## One-time setup (about 5 minutes)

Open [Cloud Shell](https://shell.cloud.google.com/?show=terminal) signed in as
the owner of the `speakup-ca500` project (billing must be on), and paste:

```sh
PROJECT=speakup-ca500
gcloud config set project $PROJECT
gcloud services enable storage.googleapis.com iam.googleapis.com

# Live and dev buckets, private, in the same region as the API.
for B in speakunshaken-coach speakunshaken-coach-dev; do
  gcloud storage buckets create gs://$B --location=us-central1 \
    --uniform-bucket-level-access --public-access-prevention
done

# Browsers on the site may upload (PUT) and play (GET) with signed links.
cat > cors.json <<'JSON'
[{"origin": ["https://speakunshaken.com", "https://www.speakunshaken.com",
             "https://dev.speakunshaken.com", "https://speakup-ca500.web.app",
             "https://speakup-dev-fbb4b.web.app", "http://localhost:8080"],
  "method": ["GET", "HEAD", "PUT"],
  "responseHeader": ["Content-Type", "Content-Length", "Content-Range", "Accept-Ranges"],
  "maxAgeSeconds": 3600}]
JSON
# Live: after 12 months, files move to Archive storage instead of being
# deleted, and a deleted file can be brought back for 30 days.
cat > lifecycle-live.json <<'JSON'
{"rule": [{"action": {"type": "SetStorageClass", "storageClass": "ARCHIVE"},
           "condition": {"age": 365, "matchesStorageClass": ["STANDARD"]}}]}
JSON
gcloud storage buckets update gs://speakunshaken-coach --cors-file=cors.json \
  --lifecycle-file=lifecycle-live.json --soft-delete-duration=30d
# Dev: test files delete themselves after 3 days, so testing costs nothing.
cat > lifecycle-dev.json <<'JSON'
{"rule": [{"action": {"type": "Delete"}, "condition": {"age": 3}}]}
JSON
gcloud storage buckets update gs://speakunshaken-coach-dev --cors-file=cors.json \
  --lifecycle-file=lifecycle-dev.json --clear-soft-delete

# A service account that can only touch these two buckets, and its key.
gcloud iam service-accounts create coach-storage --display-name="Coach recordings"
SA=coach-storage@$PROJECT.iam.gserviceaccount.com
for B in speakunshaken-coach speakunshaken-coach-dev; do
  gcloud storage buckets add-iam-policy-binding gs://$B --member=serviceAccount:$SA --role=roles/storage.objectAdmin
done
gcloud iam service-accounts keys create key.json --iam-account=$SA
base64 -w0 key.json; echo
rm key.json
```

The last command prints one long line: the key, base64-encoded. Copy it.

## Vercel settings (public-speaking-backend project)

Settings, Environment Variables:

| Name | Value |
| --- | --- |
| `COACH_STORAGE_KEY` | the long line from above |
| `COACH_BUCKET` | `speakunshaken-coach` |
| `DEV_COACH_BUCKET` | `speakunshaken-coach-dev` (the dev branch uses this bucket) |
| `ADMIN_EMAILS` | must include `s.emadaltaki@gmail.com` (and `DEV_ADMIN_EMAILS`, if set, for dev) |

Then redeploy. When it works, the deployment's log says "coach recordings are
stored in Google Cloud Storage" on start, and the coach page stops showing
"Video storage isn't set up yet".

Treat the key like a password: anyone with it can read and delete recordings.
To replace it, make a new key the same way, update `COACH_STORAGE_KEY`, then
delete the old key under IAM, Service accounts, coach-storage, Keys.
