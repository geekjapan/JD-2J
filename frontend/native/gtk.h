#include <gtk/gtk.h>

static GtkWidget *panel, *layout, *widgets[64];
static gboolean closed;

static void click(GtkButton *button, gpointer data) { action = GPOINTER_TO_INT(data); }
static void quit(GtkWidget *window, gpointer data) { closed = TRUE; }

static int nw_open(int w,int h) {
    if (!gtk_init_check(NULL,NULL)) return 0;
    panel=gtk_window_new(GTK_WINDOW_TOPLEVEL);
    gtk_window_set_title(GTK_WINDOW(panel),"JD-2J");
    gtk_window_set_resizable(GTK_WINDOW(panel),FALSE);
    gtk_window_set_default_size(GTK_WINDOW(panel),w,h);
    g_signal_connect(panel,"destroy",G_CALLBACK(quit),NULL);
    layout=gtk_fixed_new();
    gtk_container_add(GTK_CONTAINER(panel),layout);
    return 1;
}
static int nw_add(int id,int kind,const char *s,int x,int y,int w,int h) {
    GtkWidget *v,*container=NULL;
    kinds[id]=kind;
    if (kind==Button) {
        v=gtk_button_new_with_label(s);
        g_signal_connect(v,"clicked",G_CALLBACK(click),GINT_TO_POINTER(id));
    } else if (kind==Choice) {
        v=gtk_combo_box_text_new();
        GtkCellRenderer *cell=gtk_cell_renderer_text_new();
        gtk_cell_layout_clear(GTK_CELL_LAYOUT(v));
        g_object_set(cell,"ellipsize",PANGO_ELLIPSIZE_END,"width-chars",2,NULL);
        gtk_cell_layout_pack_start(GTK_CELL_LAYOUT(v),cell,TRUE);
        gtk_cell_layout_set_attributes(GTK_CELL_LAYOUT(v),cell,"text",0,NULL);
    } else if (kind==Queue || kind==Memo) {
        container=gtk_scrolled_window_new(NULL,NULL);
        gtk_scrolled_window_set_policy(GTK_SCROLLED_WINDOW(container),GTK_POLICY_NEVER,GTK_POLICY_AUTOMATIC);
        gtk_scrolled_window_set_shadow_type(GTK_SCROLLED_WINDOW(container),GTK_SHADOW_IN);
        if(kind==Queue){
            v=gtk_list_box_new();
            gtk_list_box_set_selection_mode(GTK_LIST_BOX(v),GTK_SELECTION_SINGLE);
        } else {
            v=gtk_text_view_new();
            gtk_text_view_set_wrap_mode(GTK_TEXT_VIEW(v),GTK_WRAP_WORD_CHAR);
            gtk_text_view_set_editable(GTK_TEXT_VIEW(v),FALSE);
            gtk_text_view_set_cursor_visible(GTK_TEXT_VIEW(v),FALSE);
            gtk_text_view_set_left_margin(GTK_TEXT_VIEW(v),8);
            gtk_text_view_set_top_margin(GTK_TEXT_VIEW(v),6);
        }
        gtk_container_add(GTK_CONTAINER(container),v);
    } else if(kind==Entry || kind==Secret) {
        v=gtk_entry_new();
        gtk_entry_set_width_chars(GTK_ENTRY(v),2);
        gtk_entry_set_placeholder_text(GTK_ENTRY(v),s);
        gtk_entry_set_visibility(GTK_ENTRY(v),kind!=Secret);
    } else {
        v=gtk_label_new(s);
        gtk_label_set_xalign(GTK_LABEL(v),0);
        gtk_label_set_ellipsize(GTK_LABEL(v),PANGO_ELLIPSIZE_END);
        if(kind==Heading) {
            PangoAttrList *attrs=pango_attr_list_new();
            pango_attr_list_insert(attrs,pango_attr_scale_new(1.25));
            gtk_label_set_attributes(GTK_LABEL(v),attrs);
            pango_attr_list_unref(attrs);
        }
    }
    atk_object_set_name(gtk_widget_get_accessible(v),s);
    widgets[id]=v;
    if (!container) container=v;
    gtk_widget_set_size_request(container,w,h);
    gtk_fixed_put(GTK_FIXED(layout),container,x,y);
    return 1;
}
static void nw_rename(int id,const char *s) {
    AtkObject *a=gtk_widget_get_accessible(widgets[id]);
    atk_object_set_description(a,gtk_entry_get_placeholder_text(GTK_ENTRY(widgets[id])));
    atk_object_set_name(a,s);
}
static int nw_show(void) {
    gtk_widget_show_all(panel);
    return gtk_widget_get_visible(panel);
}
static int nw_poll(void) {
    action=0;
    for(int i=0;i<32 && !action && !closed && gtk_events_pending();i++) gtk_main_iteration_do(FALSE);
    return closed ? -1 : action;
}
static void nw_set(int id,const char *s) {
    GtkWidget *v=widgets[id];
    if(kinds[id]==Memo) gtk_text_buffer_set_text(gtk_text_view_get_buffer(GTK_TEXT_VIEW(v)),s,-1);
    else if(kinds[id]==Button) {
        gtk_button_set_label(GTK_BUTTON(v),s);
        atk_object_set_name(gtk_widget_get_accessible(v),s);
    } else if(kinds[id]==Entry || kinds[id]==Secret) gtk_entry_set_text(GTK_ENTRY(v),s);
    else gtk_label_set_text(GTK_LABEL(v),s);
}
static char *nw_get(int id) {
    GtkWidget *v=widgets[id];
    if(kinds[id]==Memo) {
        GtkTextBuffer *b=gtk_text_view_get_buffer(GTK_TEXT_VIEW(v));
        GtkTextIter first,last;
        gtk_text_buffer_get_bounds(b,&first,&last);
        char *raw=gtk_text_buffer_get_text(b,&first,&last,FALSE);
        char *result=strdup(raw);
        g_free(raw);
        return result;
    }
    return strdup(kinds[id]==Label || kinds[id]==Heading ? gtk_label_get_text(GTK_LABEL(v)) : gtk_entry_get_text(GTK_ENTRY(v)));
}
static void nw_enable(int id,int yes) {gtk_widget_set_sensitive(widgets[id],yes);}
static void nw_clear(int id) {
    if(kinds[id]==Queue) {
        GList *children=gtk_container_get_children(GTK_CONTAINER(widgets[id]));
        for(GList *l=children;l;l=l->next) gtk_widget_destroy(l->data);
        g_list_free(children);
    } else gtk_combo_box_text_remove_all(GTK_COMBO_BOX_TEXT(widgets[id]));
}
static void nw_append(int id,const char *s) {
    if(kinds[id]==Queue) {
        GtkWidget *row=gtk_label_new(s);
        gtk_label_set_xalign(GTK_LABEL(row),0);
        gtk_label_set_ellipsize(GTK_LABEL(row),PANGO_ELLIPSIZE_MIDDLE);
        gtk_widget_set_margin_start(row,8);
        gtk_widget_set_size_request(row,1,30);
        gtk_list_box_insert(GTK_LIST_BOX(widgets[id]),row,-1);
        atk_object_set_name(gtk_widget_get_accessible(gtk_widget_get_parent(row)),s);
        gtk_widget_show_all(gtk_widget_get_parent(row));
    } else gtk_combo_box_text_append_text(GTK_COMBO_BOX_TEXT(widgets[id]),s);
}
static void nw_select(int id,int at) {
    if(kinds[id]==Queue) {
        GtkListBox *list=GTK_LIST_BOX(widgets[id]);
        gtk_list_box_select_row(list,at<0 ? NULL : gtk_list_box_get_row_at_index(list,at));
    } else gtk_combo_box_set_active(GTK_COMBO_BOX(widgets[id]),at);
}
static int nw_selection(int id) {
    if(kinds[id]!=Queue) return gtk_combo_box_get_active(GTK_COMBO_BOX(widgets[id]));
    GtkListBoxRow *row=gtk_list_box_get_selected_row(GTK_LIST_BOX(widgets[id]));
    return row ? gtk_list_box_row_get_index(row) : -1;
}
static void nw_update(int id,int at,const char *s) {
    GtkListBoxRow *row=gtk_list_box_get_row_at_index(GTK_LIST_BOX(widgets[id]),at);
    gtk_label_set_text(GTK_LABEL(gtk_bin_get_child(GTK_BIN(row))),s);
    atk_object_set_name(gtk_widget_get_accessible(GTK_WIDGET(row)),s);
}
#ifdef JD2J_PROBE
static int nw_scroll(int id,int end) {
    GtkWidget *box=gtk_widget_get_ancestor(widgets[id],GTK_TYPE_SCROLLED_WINDOW);
    GtkAdjustment *a=gtk_scrolled_window_get_vadjustment(GTK_SCROLLED_WINDOW(box));
    if (end) gtk_adjustment_set_value(a,gtk_adjustment_get_upper(a));
    return (int)gtk_adjustment_get_value(a);
}
static int nw_press(int id) {
    action=0;
    if(id<0) { gtk_window_close(GTK_WINDOW(panel)); return closed ? -1 : 0; }
    if(gtk_widget_get_sensitive(widgets[id])) gtk_button_clicked(GTK_BUTTON(widgets[id]));
    return action;
}
#endif
