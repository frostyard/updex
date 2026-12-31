# Docs impact

Only the snosi system image service changes: it flushes the boot partition before confirming the requested order and advises a normal restart if the flush fails. The public guide's extension rollback and separate manual `bootc rollback` instructions still apply.
