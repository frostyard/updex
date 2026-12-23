# Docs impact

This changes only the failure text and the `enable.next_action_message` of a `catalog add` whose final sysext refresh failed and was rolled back. Successful adds and the commands the website guide walks through are unchanged, and the guide does not describe refresh-failure output. The behaviour is documented in the CLI reference and SDK API specification, so no guide change is needed.
