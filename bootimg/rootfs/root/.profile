# Console of the hcimig boot image: every interactive login gets the menu.
case "$-" in *i*) [ -z "$HCIMIG_MENU" ] && { export HCIMIG_MENU=1; /usr/bin/hcimig-menu; } ;; esac
