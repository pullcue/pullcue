# Post pull requests in a channel

A channel can have PullCue post pull requests in it, so that a team sees what is waiting for its review without anyone watching GitHub. What gets posted is decided by the channel's rules, which anyone on the team can manage from the channel itself.

<!-- SCREENSHOT images/channel-post.png
Shows: a channel with one PullCue post: "Review requested from <org>/<team>", the line with the repository, the pull request's number and its title, "By <login> (@<Slack user>)" and "Labels: <label>". Under it, a thread with one reply, "Approved by <login>", and a reaction on the post.
Purpose: the main picture of this page: a post and how it is followed up.
-->

## What a rule says

A rule belongs to one channel, and says which pull requests are posted there.

| In the form | Meaning |
|---|---|
| **Organization** | The GitHub organization, or personal account, that owns the repositories |
| **Repositories** | One or more repositories, separated by commas. Only their pull requests are posted |
| **Team** | A GitHub team, by its slug, such as `payments`. The rule matches pull requests that ask for this team's review. Leave it empty to match every pull request in the repositories |
| **Must have labels** | Labels that must all be on the pull request |
| **Skip if labelled** | If any of these labels is on the pull request, the rule does not match |
| **When approved**, **When merged**, **When closed** | What PullCue does to the post when that happens. See [Following up](#following-up) |

## Before you start

- **Invite PullCue to the channel.** Run `/invite @PullCue` there. It can only post in channels it is a member of, public or private.
- **Connect your GitHub account,** if you have not. See [Connect your GitHub account](connect.md). Anyone can look at a channel's rules, but only a linked user can change them.

## Add a rule

1. **In the channel, run `/pullcue add`.** A form opens that only you can see.

   <!-- SCREENSHOT images/rule-form.png
   Shows: the "Add a rule" form: the line that begins "PullCue posts each pull request that matches this rule in #<channel> once", then Organization, Repositories, Team, Must have labels, Skip if labelled and the three "When" menus, filled in with example values (api, web / payments / frontend).
   -->

2. **Fill it in and press Save.** If something is wrong, the form stays open and says what, beside the field.
3. **PullCue shows the channel's rules,** with the new one in it.

The rule posts to the channel you ran the command in. The form has no field for the channel.

## See, change and delete rules

Run `/pullcue list` in the channel.

<!-- SCREENSHOT images/rule-list.png
Shows: the "Channel rules" window for a channel with two rules. Each rule shows Organization, Repositories, Team requested and its labels, then When approved, When merged and When closed, with the menu at its right open on one of them to show Edit and Delete. The "Add a rule" button is at the bottom.
-->

- Each rule shows what it matches and what happens afterwards. Its organization, repositories and team link to GitHub.
- The menu beside a rule has **Edit**, which opens the same form, and **Delete**, which asks you to confirm.
- **Add a rule** is at the bottom.
- To move a rule to another channel, delete it and add it there.

## Who can change a rule

There is no administrator. You can add, change or delete a rule if **your GitHub account can read every repository the rule names**. You do not need to have written the rule, or to be in the team it names.

This is because a post shows a pull request's title, author and labels to everyone in the channel, including people who cannot see the repository on GitHub. Whoever decides where a repository's pull requests appear must be someone who is allowed to see them.

## What gets posted, and when

- **Once per pull request.** PullCue posts when a pull request first matches the rule: when it is opened, when the team's review is requested, when a label is added or removed, or when a draft is marked ready for review.
- **Drafts are not posted** until they are ready for review.
- **The post names the author,** and mentions their Slack user if they have connected.
- **The post stays** if the pull request stops matching later, for example when a label is removed.
- **A new rule looks forward.** It posts pull requests that match from now on. One that is already open is posted the next time something about it changes, such as a label being added.
- **Two rules in one channel** that match the same pull request post it once. The first rule in the list decides what follows.
- **Rules in different channels** each post it, once in each channel.

## Following up

For each of approved, merged and closed, a rule says what PullCue does to its post.

| Choice | What you see |
|---|---|
| **Do nothing** | Nothing |
| **Add a reaction** | A reaction on the post |
| **Reply in thread** | A reply under the post, such as "Approved by alice, bob", "Merged" or "Closed without merging" |
| **Reply in thread, also in channel** | The same reply, also shown in the channel |
| **Post a new message** | A new message in the channel that names the pull request |

<!-- SCREENSHOT images/channel-followups.png
Shows: three posts in a channel, one for each style: one with a reaction only, one with a thread reply "Merged", and one followed by a new message "Closed without merging" that names the pull request.
-->

- **"Approved" means every approval it needs,** the same as the [Ready to merge](personal-notifications.md#ready-to-merge) message.
- **Which reactions are used** is set for your whole organization by whoever installed PullCue.

## An example: splitting a team's pull requests

The payments team wants frontend pull requests in one channel and everything else in another. They add one rule in each channel, with opposite labels.

| In the form | Added in `#payments-frontend` | Added in `#payments-reviews` |
|---|---|---|
| Organization | `acme` | `acme` |
| Repositories | `api, web` | `api, web` |
| Team | `payments` | `payments` |
| Must have labels | `frontend` | |
| Skip if labelled | | `frontend` |
| When approved | Reply in thread | Add a reaction |
| When merged | Reply in thread, also in channel | Add a reaction |
| When closed | Do nothing | Reply in thread |

## Next

[Commands](commands.md).
