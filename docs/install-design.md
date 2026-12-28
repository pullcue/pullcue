# PullCue install process: the design behind it

Status: built, 2026-12-18. Setup mode, the setup page, the status page, the container image, the Helm chart, the deb and rpm packages, the tarball and the release workflow are built. No release has been made yet, so the image, the chart and the packages the install pages name have not been published. The Slack half of the setup page has been run in a browser against the real Slack, for a Grid organisation. Its GitHub half was run in a browser in an earlier form, and registering an enterprise-owned app by hand with the page has been done on github.com. An org-level Slack install made by hand, GitHub Enterprise Server and Doppler follow GitHub's, Slack's and Doppler's documentation and have not been tried against the real thing. See [Open questions](#open-questions).

The steps of an install are in [installation/](installation/index.md), written for the people who install PullCue. This note gives the reasons behind them and repeats none of them. What setup mode serves, and how the setup page and the status page work, is in [implementation.md](implementation.md#setup-mode). How the image, the chart and the packages behave is in [design.md](design.md#packaging).

## PullCue never stores credentials

PullCue reads its credentials when it starts, from environment variables or files, and holds them only in memory. It never writes them anywhere: not to a file, not to its store, not to a Kubernetes Secret.

- **The customer already has a place for secrets.** It may be a file on a server, Kubernetes Secrets, Doppler, Vault or something else. Writing to each would take code and permissions for each, and where an operator owns the Secret, such as Doppler's or External Secrets', anything PullCue wrote would be overwritten. Reading environment variables and files works with all of them.
- **PullCue needs no write access to anything that holds a secret.** It has no access to the cluster, and the package's service cannot write its own configuration directory.
- **Nothing is generated at install time.** The chart creates no Secret, so it behaves the same under Argo CD and Flux as under `helm install`.

So the setup page hands each app's credentials to a person, as a block of `KEY=value` lines, and that person stores it. The credentials of a GitHub App or a Slack App that the setup page creates come to PullCue first, so the page holds them in memory until they are saved, for an hour at most:

- **GitHub's values** exist only in the answer GitHub gives once. After they are saved, the App ID and the private key stay for the rest of that hour, to check the installation.
- **The new Slack App's** client secret and app-level token are held from its creation, for an hour. The client secret goes as soon as the bot token arrives. The two tokens are then held for an hour from the install, so that a slow install does not shorten the time to save them. PullCue never reads the signing secret and the verification token out of Slack's answer, since Socket Mode needs neither.
- **The configuration token** that creates the Slack App is never held. See [The configuration token](#the-configuration-token).
- **The tokens of a Slack App made by hand** come from the person, so the page only checks them and forgets them.

The page also remembers what is no secret, such as which Slack App it created and where the bot connects, so that the setup home can show how far each half has got. It keeps that in the data store too, for 30 days, so that a restart does not lose what was done. No secret is ever written there, and neither is the text of an error, which could hold one.

Only three responses carry a secret: the screen that shows the GitHub block, the screen that shows the new Slack App's block, and the answer to a check of two Slack tokens that passes. A block's Download link is a `data:` address, so that no path of PullCue's serves one. Safari on an iPhone does not save a file from a `data:` address, so the pages' script puts a `blob:` address in its place, which only the browser that made it can open.

## Two halves

The GitHub App and the Slack App are set up separately, and each ends in its own block: five lines for GitHub, two for Slack.

- **Different people do them.** An owner of the GitHub organisation creates the GitHub App. Someone who can install apps in Slack creates the Slack App. In a larger company they are rarely the same person, and they may do it on different days.
- **Each half is stored on its own.** With plain Kubernetes Secrets each has its own Secret, so storing the second does not touch the first. The app ID and the client ID are not secret, but they travel in the GitHub block so that the half is one thing to store.
- **The Slack half has two ways.** From the setup page, the person pastes one token, clicks **Allow** on Slack and saves the block. By hand, the person creates the Slack App from a link and collects its two tokens.
- **By hand, the Slack half needs nothing from PullCue.** The manifest in the link names no address, because Slack is reached over Socket Mode, so the Slack App can be made before PullCue is deployed, and without HTTPS. The setup page has the same links and can check the two tokens, but using it is optional.
- **By hand, the app-level token comes first.** After creating the Slack App, Slack shows the page where its app-level token is made, and the bot token exists only once the Slack App is installed. So the setup page and the install page ask for them in that order.

## The setup token decides the mode

While the setup token is set, PullCue is in setup mode, whatever else is configured. Without it, PullCue runs normally, or names the credential that is missing or refused and exits. Nothing else decides.

- **Setup lasts until the person says it is over.** Each half ends with storing secrets and a restart. PullCue cannot tell whether the person has more to set up, so credentials that work do not end setup mode. Removing the token does, and it is the last step of an install.
- **A working deployment has a way back to the setup page,** for example to make a new GitHub App: set a token and restart.
- **One thing to set, not two.** The password of the setup page is also the switch. It must be at least 20 characters, since it is all that protects a page that shows a private key.
- **Half-finished is the normal state during an install.** The halves arrive one at a time, and each is stored and followed by a restart. Exiting until both are present would leave nothing to show the person what is still missing, and a crash loop on Kubernetes in the meantime.
- **Without the token, a missing or refused credential is a mistake** in a working deployment, so PullCue names it and exits, as an operator expects.
- **A service that cannot be reached is not a refusal.** A deployment without the token that restarts while GitHub or Slack is down starts normally and warns.
- **A token left set is a deployment that sends nothing.** That is the cost of the rule. The setup home has a banner that says PullCue is in setup mode and how to leave it, the log says so at every start, and the install pages end with removing the token. `/healthz` still answers 200, because PullCue is doing what it was told to, and a 503 would raise the wrong sort of alarm.
- **Storing a block means a restart.** PullCue reads its configuration once, when it starts, as it does in normal mode. There is no live reloading.

Setup mode is the one place where PullCue assumes a single copy. It keeps in memory the credentials of a new GitHub App and a new Slack App, the states of the manifest flow and of the Slack App's install, and what each half has done since PullCue started. What it keeps in the data store is one record, which a second copy would overwrite. A deployment runs one copy during setup.

Setup mode opens the data store, as normal mode does, so that a wrong project, a missing role or a directory PullCue cannot write to is found while someone is setting PullCue up, and not at the first start without the token. A store that cannot be opened does not stop setup mode. All that is lost without it is the memory of what was done, at the next restart, and the page is where the person installing can read what is wrong. The setup page tries again each time it is loaded, so a role granted in the meantime needs no restart.

## The manifest flow

GitHub can register an app from a manifest: a JSON description of the app that a web page posts to GitHub's registration form. The owner confirms the app's name, and GitHub creates the app and sends the browser back with a one-time code. Exchanging that code, within an hour, gives the app's ID, client ID, client secret, webhook secret and private key. That is the only time GitHub hands out the private key.

- **Nothing is typed into GitHub.** The manifest carries the name, the addresses, the permissions and the events from the same declaration that PullCue checks its registration against, so a registration made this way matches what the release needs.
- **The name is PullCue followed by the owner,** because a GitHub App's name must be unique across GitHub.
- **The owner may be an organisation or a personal account.** GitHub's form has a different address for each, and `PULLCUE_GITHUB_OWNER` does not say which, so PullCue asks GitHub.
- **An app under the wrong account is refused.** GitHub's form for a personal account creates the app under whichever account is signed in, which may not be the one `PULLCUE_GITHUB_OWNER` names. PullCue serves only the app's owner, so such an app would see none of the right account's repositories. The setup page says so on the return from GitHub, before anyone saves its credentials.
- **The return from GitHub needs no sign-in.** The one-time code is worth more than the session: if the sign-in cookie were lost on the way, the code would be wasted and the half-made app would have to be deleted. The state value the page gave out is enough, since it works once. Showing the block does need the sign-in.
- **The app's setup URL is `/github/installed`.** GitHub sends the owner there after installing the app, and keeps that address in the registration for good. It is under `/github/` so that every deployment already routes it, and outside setup mode it answers a short page, so that an owner who changes the installation later does not land on a missing page. In setup mode it leads to the setup page's screen that says where the app is installed. It reads no parameter, because the `installation_id` GitHub adds can be forged, and that screen asks GitHub for the installations instead. Outside setup mode the page does read it, to tell someone who installed the app on an account that does not own it that PullCue uninstalls itself from there. It asks GitHub whose the installation is, so a forged number leads to nothing that PullCue would not do by itself.
- **PullCue never deletes a GitHub App.** GitHub has no call for it. When someone creates a second app without deleting the first, the setup page says to delete the first. PullCue can ask GitHub whether it is gone only while it holds its key, for an hour. After that the page says that it cannot check.
- **Setup mode uninstalls nothing.** An app that is installed on another account than its owner's may be on the wrong account, or belong to the wrong one, and only the person knows which. The setup page names both accounts and gives the ways out.
- **The private key passes through PullCue once,** on its way from GitHub to the person's screen. That is unavoidable with this flow. A policy that forbids it can generate a new key after setup, or register by hand.

### Registering by hand

GitHub's manifest flow does not support an app owned by an enterprise, which is what an install across several organisations needs. What decides it is how many organisations PullCue watches, and not whether there is an enterprise: one organisation in an enterprise can own the app itself. So the setup page and the install pages open with that choice, and "by hand" names only the way, not who it is for. For an enterprise, and for a key that must never pass through a service, the setup page builds a link to GitHub's registration form with the fields filled in as URL parameters, from the same declaration as the manifest. One field stays empty: the webhook secret, which URL parameters cannot carry, so the page makes one in the browser and the person pastes it in. It makes one only when a button is clicked. If it made one each time it loaded, a page loaded again would put a secret in the block that GitHub does not have, with nothing to show for it. Like everything else typed or made on that page, it does not reach PullCue from there. The setup URL is filled in, so that GitHub sends the person to PullCue after installing, as for an app created from the manifest. The same page makes the block of secrets in the browser from the values the person collects, so the key still never passes through PullCue. The install pages also give the fields as a table, for anyone who would sooner not use the link.

## The configuration token

Slack has no flow like GitHub's, where a page posts a manifest and gets the credentials back. What it has is an API that creates a Slack App from a manifest, for whoever holds an app configuration token. A person generates one on Slack's page, for one workspace. PullCue asks for that token because it makes the Slack half much shorter: one paste in place of two, with no scope to choose and nothing to look for in Slack's settings. Slack's answer holds the app-level token, and the install gives the bot token.

The cost is what the token can do. For 12 hours it can create, change and delete any Slack App the person has in that workspace. So:

- **It is used at once and never held.** PullCue reads it from the form, sends it in the header of two calls, one that creates the Slack App and one that sets its icon, and drops it. It is in no page, address or log line, and a failed creation asks for it again.
- **The refresh token is refused.** Slack shows it beside the access token, and it could be exchanged for new configuration tokens after the 12 hours. PullCue needs the access token only.
- **The person deletes it.** The last screen puts that first in what is left to do. Deleting it on Slack ends it at once, and the Slack App's own two tokens keep working.
- **The way by hand stays.** It needs no configuration token, for anyone whose policy forbids handing one over.

The rest follows from how Slack works:

- **PullCue shows a screen of its own between creating and installing.** Going straight on to Slack would save a click, but a browser applies a page's `form-action` policy to the redirects that follow a form, so the policy would have to name Slack's hosts. The screen is also where a cancelled install, or one waiting for an admin's approval, is picked up again.
- **The manifest names one address,** your base URL followed by `/setup/slack/installed`, where Slack sends the browser after the install. It is under `/setup`, so it opens no new path. It stays in the Slack App afterwards, and is of no use without the client secret.
- **It needs HTTPS,** because Slack sends a browser back only to an HTTPS address. Without it, the setup page offers the way by hand.
- **The return from Slack needs the sign-in,** unlike the return from GitHub. A lost code costs one more click on the install button, not a half-made GitHub App to delete.
- **Both tokens are checked after the install,** as for a Slack App made by hand, so that a fault shows before the block is saved and not after a restart.
- **Enterprise Grid takes the same path.** Slack makes no configuration token for a whole organisation, but one of any of its workspaces can create a Slack App that can be installed for all of it. So the first screen asks which it is for, and that choice sets one manifest setting. PullCue checks which of the two Slack installed, because Slack's page lets the person pick a workspace all the same, and PullCue would then serve that workspace alone.
- **PullCue never deletes a Slack App.** It keeps no token that could. Two Slack Apps in a workspace would share the `/pullcue` command, so when PullCue knows of one already, the page says to delete it first, and how.

## Checking the result

Each half is checked when PullCue starts, and the checks are the same in setup mode and in normal mode, except that while the setup token is set the GitHub check also lists the installations, for the setup page. A half is working when GitHub or Slack accepts its credentials and the registration has what the release needs. The client secret and the webhook secret cannot be tested on their own: they are proven by the first account link and the first webhook, and the setup page says so.

Once PullCue runs normally, the status page takes over. It reads GitHub, Slack and the store each time it is drawn, so it shows the deployment as it is rather than as it was at startup. It has no sign-in, because it is on a port of its own that only the same machine or pod can reach. The main port does not serve it, so a proxy or an ingress that forwards every path does not publish it. A customer whose proxy makes people sign in can say so in the configuration, and the main port then serves the page too. Or they name a GitHub team, and PullCue asks for a sign-in with GitHub there. The local port stays without one, so that a sign-in that cannot work, for want of a right client secret or a reachable GitHub, never hides the page that says what is wrong.

## Open questions

- **An enterprise-owned app.** One was registered by hand on github.com on 2026-12-28, with the link the setup page gives, and installed on two of the enterprise's organisations. PullCue checked it in setup mode, and then ran normally with it: webhooks came from both organisations, and a person linked two GitHub accounts and subscribed to repositories of the enterprise. Uninstalling the app from one of the two and installing it again needed no change in PullCue. Not seen yet: more than two organisations, and an install by someone who owns the enterprise and not the organisation.
- **The setup pages in a browser.** A GitHub App was created in a browser with an earlier form of the setup page, which confirmed that the browser posts the manifest under the page's content security policy, that GitHub's answer held a webhook secret, that the `data:` Download link saves the block, and that `<web>/apps/<slug>/installations/new` is the app's install page. The screens as they now are, and their script, are driven in Chromium against stand-ins for GitHub and Slack by `dev/browser/test.sh`. A person has used the Slack half in a browser with the real Slack, for a Grid organisation.
- **GitHub Enterprise Server and Enterprise Managed Users.** Both paths need checking there.
- **Creating the Slack App from the setup page.** The route was first tried against the real Slack with a test program, for one workspace. A configuration token created a Slack App with a working app-level token, the install came back with the sign-in cookie and gave a working bot token, and both tokens kept working after the configuration token was deleted. The setup page itself has since done it for a Grid organisation, as below. Not seen yet: what Slack sends back when the person clicks **Cancel**, what a workspace that requires approval offers and whether the same link installs the Slack App once it is approved, and whether a second install leaves the first bot token working.
- **Slack Enterprise Grid.** In a Grid sandbox, the setup page created the Slack App with a workspace's configuration token and installed it for the organisation, and Slack's page added it to a workspace. PullCue then started normally, and commands, linking, direct messages and channel posts worked there. Not seen yet: what Slack's page offers someone who is not an Org Admin or Org Owner, or an Org Admin who did not create the Slack App. We also do not know whether moving from a workspace install to an org-level one changes the bot token.
- **One Slack manifest.** If a manifest with `org_deploy_enabled` also installs on a standalone workspace, the install pages need only one link.
- **Growing from one GitHub organisation to several.** An org-owned app cannot be installed on a second organisation, so the customer would register a new enterprise-owned app by hand and swap the credentials. Identity links are keyed on users and would be kept, but routing data is keyed on the installation ID and would need carrying over. Not designed yet.
- **Local testing and the base URL.** The base URL is registered with GitHub, and free tunnel addresses change between runs. A tester either needs a stable tunnel address or has to edit the test GitHub App each time.
- **Helm 3.** The install pages say Helm 3.8 or later. The chart has been tested with Helm 4 only. It uses only template functions that Helm 3 has.
- **Doppler.** The Doppler page's operator, annotation and Secret follow Doppler's documentation. A Secret of the same shape has been tested, Doppler itself has not.
- **The packages' metadata.** The packages name the project's address as their maintainer, where Debian expects an email address, and give no section. Both install, but a project address and a section are still to be chosen.

## References

- [Registering a GitHub App from a manifest](https://docs.github.com/en/apps/sharing-github-apps/registering-a-github-app-from-a-manifest)
- [Registering a GitHub App using URL parameters](https://docs.github.com/en/apps/sharing-github-apps/registering-a-github-app-using-url-parameters)
- [Creating GitHub Apps for your enterprise](https://docs.github.com/en/enterprise-cloud@latest/admin/managing-github-apps-for-your-enterprise/creating-github-apps-for-your-enterprise)
- [Configuring Slack apps with app manifests](https://docs.slack.dev/app-manifests/configuring-apps-with-app-manifests)
- [Slack's `apps.manifest.create` method](https://docs.slack.dev/reference/methods/apps.manifest.create)
- [Installing a Slack App with OAuth](https://docs.slack.dev/authentication/installing-with-oauth)
- [Using Slack Socket Mode](https://docs.slack.dev/apis/events-api/using-socket-mode/)
- [Developing Slack apps for Enterprise orgs](https://docs.slack.dev/enterprise/developing-for-enterprise-orgs/)
- [Slack organization-ready apps](https://docs.slack.dev/enterprise/organization-ready-apps)
