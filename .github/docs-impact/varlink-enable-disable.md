# Docs impact

The two new Varlink methods are an interface for programs such as ChairLift, and the Varlink interface spec describes them. The commands in the website guide stay as written, and so do the outputs that it shows. What changes in the commands is outside the guide: enable and disable now fail when another drop-in overrides the setting or a link cannot be removed, enable lists the images that it only linked, and the JSON output has the fields `reboot_required` and `linked_files`. The CLI reference describes these.
