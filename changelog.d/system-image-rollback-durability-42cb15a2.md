### Fixed
- In 2.8.1, going back to the previous system image added a flush of the filesystem at `/boot`. If that flush failed, the service advised restarting normally rather than forcing the computer off.
