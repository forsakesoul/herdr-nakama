# Using Nakama on Rex for iOS

[简体中文](rex-ios.zh-CN.md)

On your iPhone, connect to the Rex Server running Nakama with the same account you use on your computer. The server holds your model settings and teams. You don't need to install Nakama on your phone.

**Already have a team?** Open the same Rex session and tap the `O1` block to give the Owner your next task. As long as the server and member processes are still running, switching devices requires no new team or initialization.

## First-time setup

Follow the [Rex setup instructions](../README.md#running-on-rex) on the server. Load `rex/nakama.lua` and run `rex config reload`. Mac keyboard shortcuts are optional.

In a Rex terminal on your phone, run `rex actions | grep nakama`. Look for `nakama_pick`, `nakama_init` and `nakama_status`. If nothing appears, check the server, account and that account's `~/.config/rex/init.lua`.

## Create a team from your phone

1. In an idle terminal block, use `cd` to enter your project directory. Keep this block open for initialization. Nakama calls it the *anchor*.
2. Run `rex do nakama_pick` to open the floating picker. Choose models for the Owner, Workers and Advisors and enter the counts when prompted. Press Return to accept a displayed default, or enter `none` to skip Advisors. Check the directory and members, then enter `y` to confirm.
3. Check the new blocks (`O1`, `W1` and others) for sign-in or trust prompts. Once each member reports its status in Rex, return to the terminal from step 1 and run `rex do nakama_init`. Skip this step if initialization already ran automatically.
4. After initialization succeeds, give the Owner a task in `O1`. Run `rex do nakama_status` in the original terminal to check progress.

Running `rex do nakama_pick` again in the original terminal opens the team's management menu. Running `nakama pick` directly leaves out the anchor information supplied by the Rex action.

## Use the command palette to type less

Focus the original terminal, open **Command Palette** and search for `Nakama`. If the palette lists the server's custom actions, tap one below. Otherwise, use the corresponding terminal command.

| Task | Command palette | Terminal command |
| --- | --- | --- |
| Create or manage a team | Nakama: pick engines and create a team | `rex do nakama_pick` |
| Initialize | Nakama: init | `rex do nakama_init` |
| Check status | Nakama: status | `rex do nakama_status` |

See **Settings → Keyboard → Command Palette** for instructions on opening the palette. **Shortcut Groups** lets you customize the key bar. Direct bindings to server actions are unverified on iPhone. See [Rex iOS keyboard settings](https://www.superlogical.com/rex/docs/reference/ios-settings).

## After a Rex Server restart

If the blocks still have their labels but the members have returned to shells, run `nakama status` in the original terminal to find the team ID. Replace `<id>` below with that ID and run the read-only preflight.

```sh
nakama rebind --team <id> --preflight
```

Check the sessions and anchor, then rebind with the confirmation arguments requested by the preflight. See [Rex recovery details](reference.md#running-on-rex).
